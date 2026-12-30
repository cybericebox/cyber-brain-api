package client

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"math/rand/v2"
	"net"
	"net/http"
	"strconv"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/keepalive"
	"google.golang.org/grpc/status"

	"github.com/cybericebox/cyber-brain-api/chat"
	brainv2 "github.com/cybericebox/cyber-brain-api/gen/cybericebox/brain/v2"
)

// Retry says how failed calls are repeated. Zero fields take the defaults of DefaultRetry.
type Retry struct {
	// Attempts is the most tries of one call, the first included.
	Attempts int
	// MinDelay is the first pause; it doubles up to MaxDelay.
	MinDelay, MaxDelay time.Duration
}

// DefaultRetry is what a zero Retry means.
var DefaultRetry = Retry{Attempts: 4, MinDelay: 200 * time.Millisecond, MaxDelay: 5 * time.Second}

// Config describes a client.
type Config struct {
	// ControllerAddress is host:port of the controller. Chat addresses come from its answers.
	ControllerAddress string
	Credentials       Credentials
	Retry             Retry
	// CallTimeout bounds one try of a short call (default 30 s). Uploads, downloads and event streams have only the
	// caller's context.
	CallTimeout time.Duration
	// WakeTimeout is how long a chat that is being opened or woken is waited for (default chat.WakeTimeout). The context
	// ends the wait earlier.
	WakeTimeout time.Duration
	// IdleTimeout is how long an event stream may be silent before it is reopened (default chat.IdleTimeout).
	IdleTimeout time.Duration
}

const defaultCallTimeout = 30 * time.Second

// Client talks to one controller and the chats it names.
type Client struct {
	cfg        Config
	conn       *grpc.ClientConn
	controller brainv2.ControllerClient
	statistics brainv2.CreationStatisticsClient
	inference  brainv2.InferenceSettingsClient
	state      brainv2.ServerStateClient
	runs       brainv2.RunsClient
	http       *http.Client
}

// New builds a client. It dials nothing: the first call does.
func New(cfg Config) (*Client, error) {
	if err := validAddress(cfg.ControllerAddress); err != nil {
		return nil, err
	}
	tlsConfig, err := cfg.Credentials.tlsConfig()
	if err != nil {
		return nil, err
	}
	cfg.Retry = cfg.Retry.withDefaults()
	if cfg.CallTimeout <= 0 {
		cfg.CallTimeout = defaultCallTimeout
	}
	if cfg.WakeTimeout <= 0 {
		cfg.WakeTimeout = chat.WakeTimeout
	}
	if cfg.IdleTimeout <= 0 {
		cfg.IdleTimeout = chat.IdleTimeout
	}
	conn, err := dialController(cfg.ControllerAddress, tlsConfig)
	if err != nil {
		return nil, err
	}
	return &Client{cfg: cfg, conn: conn, controller: brainv2.NewControllerClient(conn), statistics: brainv2.NewCreationStatisticsClient(conn), inference: brainv2.NewInferenceSettingsClient(conn),
		state: brainv2.NewServerStateClient(conn), runs: brainv2.NewRunsClient(conn), http: newHTTPClient(tlsConfig)}, nil
}

// Close ends the connections and every call on the controller.
func (c *Client) Close() error {
	c.http.CloseIdleConnections()
	return c.conn.Close()
}

func dialController(address string, tlsConfig *tls.Config) (*grpc.ClientConn, error) {
	conn, err := grpc.NewClient(address,
		grpc.WithTransportCredentials(credentials.NewTLS(tlsConfig.Clone())),
		grpc.WithKeepaliveParams(keepalive.ClientParameters{Time: 30 * time.Second, Timeout: 10 * time.Second}),
	)
	if err != nil {
		return nil, fmt.Errorf("client: controller %q: %w", address, err)
	}
	return conn, nil
}

func newHTTPClient(tlsConfig *tls.Config) *http.Client {
	return &http.Client{
		Transport: &http.Transport{
			TLSClientConfig:     tlsConfig.Clone(),
			DialContext:         (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
			TLSHandshakeTimeout: 10 * time.Second,
			ForceAttemptHTTP2:   true,
			DisableCompression:  true,
			MaxIdleConnsPerHost: 4,
			IdleConnTimeout:     90 * time.Second,
		},
		// A redirect would carry the subject somewhere else.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

func validAddress(address string) error {
	host, port, err := net.SplitHostPort(address)
	number, numberErr := strconv.ParseUint(port, 10, 16)
	if err != nil || host == "" || numberErr != nil || number == 0 || net.JoinHostPort(host, port) != address {
		return fmt.Errorf("client: %q is not host:port", address)
	}
	for _, r := range host {
		if r == '/' || r == '@' || r == '?' || r == '#' || r <= ' ' {
			return fmt.Errorf("client: %q is not host:port", address)
		}
	}
	return nil
}

func (r Retry) withDefaults() Retry {
	if r.Attempts <= 0 {
		r.Attempts = DefaultRetry.Attempts
	}
	if r.MinDelay <= 0 {
		r.MinDelay = DefaultRetry.MinDelay
	}
	if r.MaxDelay <= 0 {
		r.MaxDelay = DefaultRetry.MaxDelay
	}
	return r
}

// pause waits before try number attempt+1: exponential with jitter, at least what the server asked for.
func (r Retry) pause(ctx context.Context, attempt int, atLeast time.Duration) error {
	delay := r.MaxDelay
	if attempt < 30 {
		delay = min(r.MinDelay<<attempt, r.MaxDelay)
	}
	delay = delay/2 + rand.N(delay/2+1)
	t := time.NewTimer(max(delay, atLeast))
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

var grpcCodes = map[codes.Code]chat.Code{
	codes.InvalidArgument: chat.CodeBadRequest, codes.Unauthenticated: chat.CodeUnauthenticated,
	codes.PermissionDenied: chat.CodeForbidden, codes.NotFound: chat.CodeNotFound,
	codes.ResourceExhausted: chat.CodeRateLimited, codes.Unavailable: chat.CodeUnavailable,
	codes.FailedPrecondition: chat.CodeNotReady, codes.Internal: chat.CodeInternal,
	codes.Aborted: chat.CodeConflict,
}

// rpcError keeps the gRPC status (status.FromError) and adds the matching sentinel of package chat.
type rpcError struct {
	err  error
	code chat.Code
}

func (e *rpcError) Error() string              { return "cyber-brain: " + e.err.Error() }
func (e *rpcError) Unwrap() error              { return e.err }
func (e *rpcError) GRPCStatus() *status.Status { return status.Convert(e.err) }
func (e *rpcError) Is(target error) bool       { return (&chat.Error{Code: e.code}).Is(target) }

func mapRPC(err error) error {
	if err == nil {
		return nil
	}
	return &rpcError{err: err, code: grpcCodes[status.Code(err)]}
}

// unary makes a controller call, repeating it while the server says to try again: Retry.Attempts times, and for an
// UNAVAILABLE as long as wait when it is set.
func unary[T any](ctx context.Context, c *Client, wait time.Duration, call func(context.Context) (T, error)) (T, error) {
	start := time.Now()
	for attempt := 0; ; attempt++ {
		tryCtx, cancel := context.WithTimeout(ctx, c.cfg.CallTimeout)
		out, err := call(tryCtx)
		cancel()
		code := status.Code(err)
		limit, _ := LimitOf(err) // waiting a moment does not make room
		again := code == codes.Unavailable || code == codes.ResourceExhausted && limit == ""
		over := attempt+1 >= c.cfg.Retry.Attempts
		if code == codes.Unavailable && wait > 0 {
			over = time.Since(start) >= wait
		}
		if err == nil || !again || over || ctx.Err() != nil {
			return out, mapRPC(err)
		}
		if waitErr := c.cfg.Retry.pause(ctx, attempt, 0); waitErr != nil {
			return out, errors.Join(waitErr, mapRPC(err))
		}
	}
}

// EnrollConfig is what the first certificate is asked with.
type EnrollConfig struct {
	ControllerAddress string
	// CAPEM verifies the controller this once; empty means the system roots. The CA of the answer is pinned afterwards.
	CAPEM []byte
	Token string
}

// Enroll makes a key and exchanges the one-time token for its certificate. It is never repeated: the token is used up.
func Enroll(ctx context.Context, cfg EnrollConfig) (Credentials, error) {
	var none Credentials
	if err := validAddress(cfg.ControllerAddress); err != nil {
		return none, err
	}
	tlsConfig := &tls.Config{MinVersion: tls.VersionTLS13}
	if len(cfg.CAPEM) > 0 {
		roots, err := pool(cfg.CAPEM)
		if err != nil {
			return none, err
		}
		tlsConfig.RootCAs = roots
	}
	key, err := NewKey()
	if err != nil {
		return none, err
	}
	csr, err := CSR(key)
	if err != nil {
		return none, err
	}
	// The handshake is made first on its own, so an untrusted controller is a *tls.CertificateVerificationError
	// (errors.As) and not only the text of a gRPC status.
	probe, err := (&tls.Dialer{Config: withALPN(tlsConfig)}).DialContext(ctx, "tcp", cfg.ControllerAddress)
	if err != nil {
		return none, fmt.Errorf("%w: %w", chat.ErrUnreachable, err)
	}
	_ = probe.Close()
	conn, err := dialController(cfg.ControllerAddress, tlsConfig)
	if err != nil {
		return none, err
	}
	defer func() { _ = conn.Close() }()
	ctx, cancel := context.WithTimeout(ctx, defaultCallTimeout)
	defer cancel()
	resp, err := brainv2.NewControllerClient(conn).Enroll(ctx, &brainv2.EnrollRequest{Token: cfg.Token, CsrPem: string(csr)})
	if err != nil {
		return none, mapRPC(err)
	}
	out := Credentials{
		CertificatePEM: []byte(resp.GetCertificate().GetCertificatePem()), KeyPEM: key,
		CAPEM: []byte(resp.GetCertificate().GetCaPem()),
	}
	if err = out.verify(); err != nil {
		return none, err
	}
	return out, nil
}

func withALPN(cfg *tls.Config) *tls.Config {
	out := cfg.Clone()
	out.NextProtos = []string{"h2"}
	return out
}

// Renew asks for a new certificate for the same key. It does not change this client: store the answer and make a new
// one. An answer without a CA keeps the pinned one.
func (c *Client) Renew(ctx context.Context) (Credentials, error) {
	var none Credentials
	old, err := c.cfg.Credentials.Leaf()
	if err != nil {
		return none, err
	}
	csr, err := CSR(c.cfg.Credentials.KeyPEM)
	if err != nil {
		return none, err
	}
	resp, err := unary(ctx, c, 0, func(ctx context.Context) (*brainv2.RenewResponse, error) {
		return c.controller.Renew(ctx, &brainv2.RenewRequest{CsrPem: string(csr)})
	})
	if err != nil {
		return none, err
	}
	out := Credentials{
		CertificatePEM: []byte(resp.GetCertificate().GetCertificatePem()), KeyPEM: c.cfg.Credentials.KeyPEM,
		CAPEM: []byte(resp.GetCertificate().GetCaPem()),
	}
	if len(out.CAPEM) == 0 {
		out.CAPEM = c.cfg.Credentials.CAPEM
	}
	if err = out.verify(); err != nil {
		return none, err
	}
	var renewed *x509.Certificate
	if renewed, err = out.Leaf(); err != nil {
		return none, err
	}
	if renewed.Subject.CommonName != old.Subject.CommonName {
		return none, fmt.Errorf("client: the renewed certificate names %q instead of %q", renewed.Subject.CommonName, old.Subject.CommonName)
	}
	return out, nil
}
