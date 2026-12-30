package braintest

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/cybericebox/cyber-brain-api/chat"
	brainv2 "github.com/cybericebox/cyber-brain-api/gen/cybericebox/brain/v2"
	"github.com/cybericebox/cyber-brain-api/run"
)

// Tenant is the tenant every enrolled client gets.
const Tenant = "test-tenant"

// Brain is the running fake. Its methods are safe for concurrent use.
type Brain struct {
	ControllerAddress string
	CAPEM             []byte
	// Token enrolls once.
	Token string

	caCert *x509.Certificate
	caKey  *ecdsa.PrivateKey
	server *tls.Certificate

	mu        sync.Mutex
	lifetime  time.Duration
	tokenUsed bool
	chats     map[string]*fakeChat
	requests  map[string]string // request_id -> chat id
	ideas     []*brainv2.Idea
	created   []*brainv2.CreationEvent
	dropped   int // how many of the first events are not kept any more
	failRPC   []*status.Status
	failHTTP  []chat.Error
	drop      chan struct{} // closed to end every event stream
	wakeDelay time.Duration
	cuts      []int64 // the next archive answers break off after that many bytes

	inferenceDefault  *brainv2.Inference
	inferenceSet      *brainv2.Inference // by the client
	inferenceKey      string
	inferenceRoleKeys map[string]string
	inferenceRevision int
	inferenceProblems map[string]brainv2.InferenceProblem
	inferenceOffered  []string
	inferenceRoles    []*brainv2.Role
	inferenceGroups   []*brainv2.RoleGroup

	state *brainv2.GetServerStateResponse

	runs      map[string]*fakeRun
	runDelay  time.Duration
	noNetwork bool
	runUse    *brainv2.EndRunResponse
}

// Chat is what the fake knows of one chat.
type Chat struct {
	ID, Subject, Address string
	Asleep, Closed       bool
	WithSource           bool
	OpenedAt, ActiveAt   time.Time
	Figures              []byte
	Source               []byte
	SourceFormat         string
	Messages             []chat.MessageRequest
	Starts, Stops        int
	Status               string
	Attachments          map[string][]byte // by attachment id
	Saved                []string
	SaveFailures         []chat.SaveFailure
	Checks               []run.CheckRequest
}

type fakeChat struct {
	Chat
	server        *httptest.Server
	events        []chat.Event
	changed       chan struct{}
	archive       []byte
	archiveName   string
	archiveFormat string
	names         map[string]string // attachment id -> file name
	wakingUntil   time.Time
}

// Start runs a fake until the test ends.
func Start(tb testing.TB) *Brain {
	tb.Helper()
	b := &Brain{Token: rand.Text(), lifetime: 30 * 24 * time.Hour, chats: map[string]*fakeChat{}, requests: map[string]string{}, drop: make(chan struct{}), runs: map[string]*fakeRun{}}
	b.inferenceDefault = &brainv2.Inference{
		Protocol: brainv2.InferenceProtocol_INFERENCE_PROTOCOL_OPENAI, BaseUrl: "https://models.example.com/v1", KeySet: true, Model: "default-model",
	}
	b.inferenceRoles, b.inferenceGroups = exampleRoles()
	b.state = &brainv2.GetServerStateResponse{Version: "test", Limits: &brainv2.Limits{}, Usage: &brainv2.Usage{}}
	if err := b.makeCA(); err != nil {
		tb.Fatalf("braintest: %v", err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		tb.Fatalf("braintest: %v", err)
	}
	b.ControllerAddress = listener.Addr().String()
	server := grpc.NewServer(grpc.Creds(credentials.NewTLS(b.tlsConfig(tls.VerifyClientCertIfGiven))))
	brainv2.RegisterControllerServer(server, &controller{b: b})
	brainv2.RegisterCreationStatisticsServer(server, &statistics{controller: controller{b: b}})
	brainv2.RegisterInferenceSettingsServer(server, &inference{controller: controller{b: b}})
	brainv2.RegisterServerStateServer(server, &serverState{controller: controller{b: b}})
	brainv2.RegisterRunsServer(server, &runs{controller: controller{b: b}})
	go func() { _ = server.Serve(listener) }()
	tb.Cleanup(func() {
		server.Stop()
		b.DropStreams()
		b.mu.Lock()
		var servers []*httptest.Server
		for _, c := range b.chats {
			servers = append(servers, c.server)
		}
		for _, r := range b.runs {
			servers = append(servers, r.server)
		}
		b.mu.Unlock()
		for _, s := range servers {
			s.Close()
		}
	})
	return b
}

func (b *Brain) makeCA() error {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "braintest CA"}, IsCA: true, BasicConstraintsValid: true,
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(365 * 24 * time.Hour), KeyUsage: x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		return err
	}
	if b.caCert, err = x509.ParseCertificate(der); err != nil {
		return err
	}
	b.caKey, b.CAPEM = key, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	serverKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}
	serverDER, err := b.sign(&x509.Certificate{
		Subject: pkix.Name{CommonName: "braintest"}, IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)},
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}, &serverKey.PublicKey, 24*time.Hour)
	b.server = &tls.Certificate{Certificate: [][]byte{serverDER}, PrivateKey: serverKey}
	return err
}

func (b *Brain) sign(template *x509.Certificate, public any, lifetime time.Duration) ([]byte, error) {
	serial, err := rand.Int(rand.Reader, big.NewInt(1<<62))
	if err != nil {
		return nil, err
	}
	template.SerialNumber = serial
	template.NotBefore = time.Now().Add(-time.Second)
	template.NotAfter = template.NotBefore.Add(lifetime)
	return x509.CreateCertificate(rand.Reader, template, b.caCert, public, b.caKey)
}

func (b *Brain) tlsConfig(clientAuth tls.ClientAuthType) *tls.Config {
	roots := x509.NewCertPool()
	roots.AddCert(b.caCert)
	return &tls.Config{Certificates: []tls.Certificate{*b.server}, ClientCAs: roots, ClientAuth: clientAuth, MinVersion: tls.VersionTLS13}
}

// SetCertificateLifetime sets how long the next issued client certificates live.
func (b *Brain) SetCertificateLifetime(d time.Duration) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.lifetime = d
}

// SetWakeDelay makes a woken chat answer chat_asleep for that long, as one that is slow to wake.
func (b *Brain) SetWakeDelay(d time.Duration) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.wakeDelay = d
}

// CutArchive makes the next archive answers break off after that many bytes, one each.
func (b *Brain) CutArchive(after ...int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.cuts = append(b.cuts, after...)
}

// SetIdeas sets what ListIdeas answers.
func (b *Brain) SetIdeas(ideas ...*brainv2.Idea) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.ideas = ideas
}

// FailController makes the next controller calls fail with these codes, one each.
func (b *Brain) FailController(failures ...codes.Code) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, code := range failures {
		b.failRPC = append(b.failRPC, status.New(code, "scripted by the test"))
	}
}

// RefuseByLimit makes the next controller call a refusal by a limit; most 0 leaves the number out.
func (b *Brain) RefuseByLimit(limit chat.Limit, most int) {
	info := &errdetails.ErrorInfo{Reason: string(limit), Domain: "cyber-brain"}
	if most > 0 {
		info.Metadata = map[string]string{"limit": strconv.Itoa(most)}
	}
	st, err := status.New(codes.ResourceExhausted, "scripted by the test").WithDetails(info)
	if err != nil {
		panic(err) // only for a status that is not an error
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.failRPC = append(b.failRPC, st)
}

// ClearFailures drops the failures that were not used.
func (b *Brain) ClearFailures() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.failRPC, b.failHTTP = nil, nil
}

// FailChat makes the next chat requests answer these errors, one each.
func (b *Brain) FailChat(failures ...chat.Error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.failHTTP = append(b.failHTTP, failures...)
}

// Chat is a copy of what the fake knows of a chat.
func (b *Brain) Chat(id string) (Chat, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	c, ok := b.chats[id]
	if !ok {
		return Chat{}, false
	}
	out := c.Chat
	out.Messages = slices.Clone(out.Messages)
	out.Saved = slices.Clone(out.Saved)
	out.SaveFailures = slices.Clone(out.SaveFailures)
	out.Checks = slices.Clone(out.Checks)
	out.Attachments = map[string][]byte{}
	for k, v := range c.Attachments {
		out.Attachments[k] = v
	}
	return out, true
}

// Sleep puts a chat to sleep: its address answers chat_asleep until WakeChat.
func (b *Brain) Sleep(id string) {
	b.mu.Lock()
	if c, ok := b.chats[id]; ok {
		c.Asleep = true
	}
	b.mu.Unlock()
	b.DropStreams()
}

// Move serves a chat at a new address and stops the old one, as a chat that a wake has moved.
func (b *Brain) Move(id string) {
	b.DropStreams()
	b.mu.Lock()
	c, ok := b.chats[id]
	b.mu.Unlock()
	if !ok {
		return
	}
	old, next := c.server, b.serve(id)
	b.mu.Lock()
	c.server, c.Address = next, next.Listener.Addr().String()
	b.mu.Unlock()
	old.Close()
}

// DropStreams ends every open event stream, as a broken connection.
func (b *Brain) DropStreams() {
	b.mu.Lock()
	defer b.mu.Unlock()
	close(b.drop)
	b.drop = make(chan struct{})
}

// RemoveAfter is how long a chat of the fake stays after its last use.
const RemoveAfter = 30 * 24 * time.Hour

// AddCreationEvents adds to what ListCreationEvents gives.
func (b *Brain) AddCreationEvents(events ...*brainv2.CreationEvent) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.created = append(b.created, events...)
}

// DropCreationEvents forgets the oldest events, as after their time.
func (b *Brain) DropCreationEvents(n int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.dropped = min(b.dropped+n, len(b.created))
}

// Emit adds an event to a chat and sends it to the open streams. It returns the event's sequence number.
func (b *Brain) Emit(id string, t chat.Type, payload any) (uint64, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	c, ok := b.chats[id]
	if !ok {
		return 0, errors.New("braintest: no such chat")
	}
	return c.emit(t, payload)
}

func (c *fakeChat) emit(t chat.Type, payload any) (uint64, error) {
	event, err := chat.NewEvent(uint64(len(c.events)+1), t, payload)
	if err != nil {
		return 0, err
	}
	var status chat.Status
	if t == chat.TypeStatus && json.Unmarshal(event.Data, &status) == nil {
		c.Status = status.Status
	}
	c.events = append(c.events, event)
	close(c.changed)
	c.changed = make(chan struct{})
	return event.Seq, nil
}

// SetArchive gives a chat its finished module.
func (b *Brain) SetArchive(id, name, format string, archive []byte) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	c, ok := b.chats[id]
	if !ok {
		return errors.New("braintest: no such chat")
	}
	c.archive, c.archiveName, c.archiveFormat = archive, name, format
	_, err := c.emit(chat.TypeArchive, chat.Archive{Name: name, Size: int64(len(archive))})
	return err
}

// controller is the gRPC side.
type controller struct {
	brainv2.UnimplementedControllerServer
	b *Brain
}

func (s *controller) scripted() error {
	s.b.mu.Lock()
	defer s.b.mu.Unlock()
	if len(s.b.failRPC) == 0 {
		return nil
	}
	st := s.b.failRPC[0]
	s.b.failRPC = s.b.failRPC[1:]
	return st.Err()
}

// peerKey is the public key of the verified client certificate.
func peerCertificate(ctx context.Context) (*x509.Certificate, error) {
	if p, ok := peer.FromContext(ctx); ok {
		if info, ok := p.AuthInfo.(credentials.TLSInfo); ok && len(info.State.VerifiedChains) > 0 {
			return info.State.PeerCertificates[0], nil
		}
	}
	return nil, status.Error(codes.Unauthenticated, "a client certificate is required")
}

func (s *controller) issue(csrPEM string) (*brainv2.Certificate, *x509.CertificateRequest, error) {
	block, _ := pem.Decode([]byte(csrPEM))
	if block == nil {
		return nil, nil, status.Error(codes.InvalidArgument, "csr_pem is not PEM")
	}
	csr, err := x509.ParseCertificateRequest(block.Bytes)
	if err != nil || csr.CheckSignature() != nil {
		return nil, nil, status.Error(codes.InvalidArgument, "a bad certificate request")
	}
	s.b.mu.Lock()
	lifetime := s.b.lifetime
	s.b.mu.Unlock()
	der, err := s.b.sign(&x509.Certificate{
		Subject: pkix.Name{CommonName: Tenant}, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}, csr.PublicKey, lifetime)
	if err != nil {
		return nil, nil, status.Error(codes.Internal, err.Error())
	}
	return &brainv2.Certificate{
		CertificatePem: string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})), CaPem: string(s.b.CAPEM),
	}, csr, nil
}

func (s *controller) Enroll(_ context.Context, req *brainv2.EnrollRequest) (*brainv2.EnrollResponse, error) {
	if err := s.scripted(); err != nil {
		return nil, err
	}
	s.b.mu.Lock()
	ok := req.GetToken() == s.b.Token && !s.b.tokenUsed
	s.b.tokenUsed = s.b.tokenUsed || ok
	s.b.mu.Unlock()
	if !ok {
		return nil, status.Error(codes.Unauthenticated, "the enrollment token is refused")
	}
	cert, _, err := s.issue(req.GetCsrPem())
	if err != nil {
		return nil, err
	}
	return &brainv2.EnrollResponse{Certificate: cert}, nil
}

func (s *controller) Renew(ctx context.Context, req *brainv2.RenewRequest) (*brainv2.RenewResponse, error) {
	presented, err := peerCertificate(ctx)
	if err != nil {
		return nil, err
	}
	if err = s.scripted(); err != nil {
		return nil, err
	}
	cert, csr, err := s.issue(req.GetCsrPem())
	if err != nil {
		return nil, err
	}
	if key, ok := presented.PublicKey.(*ecdsa.PublicKey); !ok || !key.Equal(csr.PublicKey) {
		return nil, status.Error(codes.PermissionDenied, "renewal must keep the key")
	}
	return &brainv2.RenewResponse{Certificate: cert}, nil
}

// guard checks what every chat call of the controller needs.
func (s *controller) guard(ctx context.Context, subject string) error {
	if _, err := peerCertificate(ctx); err != nil {
		return err
	}
	if err := s.scripted(); err != nil {
		return err
	}
	if subject == "" {
		return status.Error(codes.InvalidArgument, "subject is required")
	}
	return nil
}

func (s *controller) OpenChat(ctx context.Context, req *brainv2.OpenChatRequest) (*brainv2.OpenChatResponse, error) {
	if err := s.guard(ctx, req.GetSubject()); err != nil {
		return nil, err
	}
	if req.GetRequestId() == "" {
		return nil, status.Error(codes.InvalidArgument, "request_id is required")
	}
	s.b.mu.Lock()
	id, repeated := s.b.requests[req.GetSubject()+"\x00"+req.GetRequestId()]
	s.b.mu.Unlock()
	if !repeated {
		id = rand.Text()
		server := s.b.serve(id)
		c := &fakeChat{server: server, changed: make(chan struct{}), Chat: Chat{
			ID: id, Subject: req.GetSubject(), Address: server.Listener.Addr().String(), WithSource: req.GetWithSource(),
			OpenedAt: time.Now(), ActiveAt: time.Now(),
			Attachments: map[string][]byte{},
		}, names: map[string]string{}}
		s.b.mu.Lock()
		s.b.chats[id], s.b.requests[req.GetSubject()+"\x00"+req.GetRequestId()] = c, id
		state := chat.StatusTalking
		if req.GetWithSource() {
			state = chat.StatusLoading
		}
		_, _ = c.emit(chat.TypeStatus, chat.Status{Status: state})
		s.b.mu.Unlock()
	}
	s.b.mu.Lock()
	defer s.b.mu.Unlock()
	return &brainv2.OpenChatResponse{Chat: s.b.chats[id].proto()}, nil
}

// owned is the chat of the subject, with the lock held by the caller.
func (s *controller) owned(subject, id string) (*fakeChat, error) {
	c, ok := s.b.chats[id]
	if !ok || c.Subject != subject || c.Closed {
		return nil, status.Error(codes.NotFound, "no such chat")
	}
	return c, nil
}

func (s *controller) WakeChat(ctx context.Context, req *brainv2.WakeChatRequest) (*brainv2.WakeChatResponse, error) {
	if err := s.guard(ctx, req.GetSubject()); err != nil {
		return nil, err
	}
	s.b.mu.Lock()
	defer s.b.mu.Unlock()
	c, err := s.owned(req.GetSubject(), req.GetChatId())
	if err != nil {
		return nil, err
	}
	if c.Asleep {
		c.Asleep, c.wakingUntil = false, time.Now().Add(s.b.wakeDelay)
	}
	c.ActiveAt = time.Now()
	return &brainv2.WakeChatResponse{Chat: c.proto()}, nil
}

func (s *controller) CloseChat(ctx context.Context, req *brainv2.CloseChatRequest) (*brainv2.CloseChatResponse, error) {
	if err := s.guard(ctx, req.GetSubject()); err != nil {
		return nil, err
	}
	s.b.mu.Lock()
	defer s.b.mu.Unlock()
	c, err := s.owned(req.GetSubject(), req.GetChatId())
	if err != nil {
		return nil, err
	}
	_, _ = c.emit(chat.TypeStatus, chat.Status{Status: chat.StatusClosed})
	c.Closed = true
	return &brainv2.CloseChatResponse{}, nil
}

func (c *fakeChat) proto() *brainv2.Chat {
	return &brainv2.Chat{ChatId: c.ID, Address: c.Address, RemoveAt: timestamppb.New(c.ActiveAt.Add(RemoveAfter))}
}

func (s *controller) ListChats(ctx context.Context, req *brainv2.ListChatsRequest) (*brainv2.ListChatsResponse, error) {
	if err := s.guard(ctx, req.GetSubject()); err != nil {
		return nil, err
	}
	s.b.mu.Lock()
	defer s.b.mu.Unlock()
	var mine []*fakeChat
	for _, c := range s.b.chats {
		if c.Subject == req.GetSubject() && !c.Closed {
			mine = append(mine, c)
		}
	}
	slices.SortFunc(mine, func(a, b *fakeChat) int { return b.ActiveAt.Compare(a.ActiveAt) })
	out := &brainv2.ListChatsResponse{}
	for _, c := range mine {
		out.Chats = append(out.Chats, &brainv2.ChatSummary{
			Chat: c.proto(), OpenedAt: timestamppb.New(c.OpenedAt), ActiveAt: timestamppb.New(c.ActiveAt),
			Awake: !c.Asleep,
		})
	}
	return out, nil
}

// statistics is the other gRPC service.
type statistics struct {
	brainv2.UnimplementedCreationStatisticsServer
	controller
}

func (s *statistics) ListCreationEvents(ctx context.Context, req *brainv2.ListCreationEventsRequest) (*brainv2.ListCreationEventsResponse, error) {
	if _, err := peerCertificate(ctx); err != nil {
		return nil, err
	}
	if err := s.scripted(); err != nil {
		return nil, err
	}
	s.b.mu.Lock()
	defer s.b.mu.Unlock()
	from := 0
	if after := req.GetAfter(); after != "" {
		n, err := strconv.Atoi(after)
		if err != nil || n < 0 || n > len(s.b.created) {
			return nil, status.Error(codes.InvalidArgument, "after is not a mark of this server")
		}
		from = n
	}
	out := &brainv2.ListCreationEventsResponse{Gap: from < s.b.dropped}
	from = max(from, s.b.dropped)
	limit := int(req.GetLimit())
	if limit <= 0 || limit > 1000 {
		limit = 1000
	}
	to := min(from+limit, len(s.b.created))
	out.Events, out.Next, out.More = s.b.created[from:to], strconv.Itoa(to), to < len(s.b.created)
	return out, nil
}

func (s *controller) ListIdeas(ctx context.Context, _ *brainv2.ListIdeasRequest) (*brainv2.ListIdeasResponse, error) {
	if _, err := peerCertificate(ctx); err != nil {
		return nil, err
	}
	if err := s.scripted(); err != nil {
		return nil, err
	}
	s.b.mu.Lock()
	defer s.b.mu.Unlock()
	return &brainv2.ListIdeasResponse{Ideas: s.b.ideas}, nil
}

// serve starts the HTTPS server of one chat.
func (b *Brain) serve(id string) *httptest.Server {
	server := httptest.NewUnstartedServer(b.handler(id))
	server.TLS = b.tlsConfig(tls.RequireAndVerifyClientCert)
	server.EnableHTTP2 = true
	server.Config.ErrorLog = discardLog()
	server.StartTLS()
	return server
}

func readAll(r io.Reader, limit int64) ([]byte, *chat.Error) {
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	switch {
	case err != nil:
		return nil, &chat.Error{Status: http.StatusBadRequest, Code: chat.CodeBadRequest, Message: err.Error()}
	case int64(len(data)) > limit:
		return nil, &chat.Error{Status: http.StatusRequestEntityTooLarge, Code: chat.CodeTooLarge}
	}
	return data, nil
}
