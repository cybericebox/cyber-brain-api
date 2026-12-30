# cyber-brain-api

Cyber Brain is a service that writes training modules for [Cyber ICE Box](https://github.com/cybericebox) in a chat: you say what the module should be, it answers, builds the module and gives you an archive. This repository is the protocol it speaks and a ready Go client for it; the service itself is not here, and to use it you need its address and a one-time token.

**Status:** protocol v2, not released. There is no tagged version yet, and both the protocol and the Go API may still change. `go get` pins the commit you took, so nothing changes under you until you update.

## Install

```sh
go get github.com/cybericebox/cyber-brain-api
```

It is an ordinary Go module (Go 1.26 or newer). Import the packages you need:

| Import path | When you need it |
|---|---|
| `github.com/cybericebox/cyber-brain-api/client` | always: certificates, chats, events, the archive |
| `github.com/cybericebox/cyber-brain-api/chat` | to read the events and to tell errors apart |
| `github.com/cybericebox/cyber-brain-api/braintest` | in your tests: a fake Cyber Brain on loopback |

`gen/cybericebox/brain/v2` is the generated gRPC code. You meet its types only in `ListIdeas`, `ListCreationEvents`, `ServerState` and the calls about the source of the models.

## From the token to the archive

The whole program ([examples/module](examples/module/main.go)); a test runs it against the fake.

```go
// Command module asks Cyber Brain for a module and saves its archive as module.zip.
//
//	BRAIN_ADDRESS=brain.example:443 BRAIN_TOKEN=... go run . "A web module about broken access control"
//
// What you type while it runs is sent to the chat, so you can answer its questions.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"os/signal"
	"time"

	"github.com/cybericebox/cyber-brain-api/chat"
	"github.com/cybericebox/cyber-brain-api/client"
)

type config struct {
	address, token  string
	caFile          string // the CA of the controller; empty: the CAs of the system
	credentialsFile string
	out             string
	wish            string
}

func main() {
	if len(os.Args) != 2 {
		log.Fatal("say in one argument what the module should be")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	err := run(ctx, config{
		address: os.Getenv("BRAIN_ADDRESS"), token: os.Getenv("BRAIN_TOKEN"), caFile: os.Getenv("BRAIN_CA_FILE"),
		credentialsFile: "credentials.json", out: "module.zip", wish: os.Args[1],
	}, os.Stdin)
	stop()
	if err != nil {
		log.Fatal(err)
	}
}

func run(ctx context.Context, cfg config, answers io.Reader) (err error) {
	c, err := connect(ctx, cfg)
	if err != nil {
		return err
	}
	defer func() { _ = c.Close() }()

	// The subject is a stable pseudonym of the person you act for: never a name or an e-mail address.
	ch, err := c.OpenChat(ctx, "person-1", client.OpenOptions{})
	if limit, most := client.LimitOf(err); limit != "" {
		return fmt.Errorf("no room for another chat (%s, at most %d): %w", limit, most, err)
	} else if err != nil {
		return err
	}
	// A program that goes on later stores ch.Ref() instead and closes the chat when nobody needs it any more.
	defer func() { err = errors.Join(err, ch.Close(context.WithoutCancel(ctx))) }()

	if err = ch.Send(ctx, cfg.wish, ""); err != nil {
		return err
	}
	go func() {
		for lines := bufio.NewScanner(answers); lines.Scan(); {
			if sendErr := ch.Send(ctx, lines.Text(), ""); sendErr != nil {
				log.Print(sendErr) // chat.ErrBusy: it is still replying or building
			}
		}
	}()

	for event, err := range ch.Events(ctx, 0) {
		if err != nil {
			return err
		}
		payload, err := event.Decode()
		if err != nil {
			return err
		}
		switch v := payload.(type) { // nil: a type this version does not know
		case *chat.Message:
			if v.Role == "assistant" {
				fmt.Println(v.Text)
			}
		case *chat.Delta:
			fmt.Print(v.Text)
		case *chat.MessageEnd:
			fmt.Println()
		case *chat.Step:
			fmt.Println(v.Key, v.Status, v.Error)
		case *chat.Failure:
			log.Print(v.Message)
		case *chat.Status:
			switch v.Status {
			case chat.StatusReady: // the module is agreed on
				if err = ch.Start(ctx); err != nil {
					return err
				}
			case chat.StatusFailed, chat.StatusStopped, chat.StatusClosed:
				return fmt.Errorf("no module: the chat is %s", v.Status)
			}
		case *chat.Archive:
			return download(ctx, ch, cfg.out)
		}
	}
	return ctx.Err()
}

// connect uses the stored credentials, renewed when it is time, or enrolls with the one-time token.
func connect(ctx context.Context, cfg config) (*client.Client, error) {
	credentials, err := load(cfg.credentialsFile)
	if errors.Is(err, fs.ErrNotExist) {
		enroll := client.EnrollConfig{ControllerAddress: cfg.address, Token: cfg.token}
		if cfg.caFile != "" {
			if enroll.CAPEM, err = os.ReadFile(cfg.caFile); err != nil {
				return nil, err
			}
		}
		if credentials, err = client.Enroll(ctx, enroll); err != nil {
			return nil, err
		}
		err = store(cfg.credentialsFile, credentials)
	}
	if err != nil {
		return nil, err
	}
	c, err := client.New(client.Config{ControllerAddress: cfg.address, Credentials: credentials})
	if err != nil {
		return nil, err
	}
	due, err := credentials.RenewDue(time.Now())
	if err != nil || !due {
		return c, err
	}
	defer func() { _ = c.Close() }()
	if credentials, err = c.Renew(ctx); err != nil {
		return nil, err
	}
	if err = store(cfg.credentialsFile, credentials); err != nil {
		return nil, err
	}
	return client.New(client.Config{ControllerAddress: cfg.address, Credentials: credentials})
}

func load(path string) (client.Credentials, error) {
	var out client.Credentials
	raw, err := os.ReadFile(path)
	if err != nil {
		return out, err
	}
	err = json.Unmarshal(raw, &out)
	return out, err
}

// store keeps the credentials for this user only. They hold the private key: a service keeps them in its secret store.
func store(path string, credentials client.Credentials) error {
	raw, err := json.Marshal(credentials)
	if err != nil {
		return err
	}
	if err = os.WriteFile(path+".new", raw, 0o600); err != nil {
		return err
	}
	return os.Rename(path+".new", path)
}

// download saves the module. The last read fails when the bytes are not the ones the server announced, so the file gets
// its name only after that.
func download(ctx context.Context, ch *client.Chat, path string) error {
	archive, err := ch.Archive(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = archive.Close() }()
	file, err := os.Create(path + ".part")
	if err != nil {
		return err
	}
	_, err = io.Copy(file, archive)
	if err = errors.Join(err, file.Close()); err != nil {
		return err
	}
	fmt.Println("saved", path, "in the format", archive.Format)
	return os.Rename(path+".part", path)
}
```

## Credentials

- `Enroll` makes a private key, which never leaves your side, and exchanges the token for a certificate. The token works once: store the `Credentials` before you do anything else, as a secret.
- Without `CAPEM`, `Enroll` checks the controller against the CAs of the system. The answer brings the CA for every later call.
- Renew when `RenewDue` says so (two thirds of the lifetime). An expired certificate cannot be renewed: every call then fails with `ErrUnavailable` or `ErrUnreachable`, as if the service were down, and you need a new token.

```go
due, err := credentials.RenewDue(time.Now())
if err != nil || !due {
	return err
}
renewed, err := c.Renew(ctx)
if err != nil {
	return err // try again later: the old certificate still works
}
if err = store(renewed); err != nil {
	return err
}
// c keeps the old certificate: make a new client, and close c when its calls have ended.
next, err := client.New(client.Config{ControllerAddress: address, Credentials: renewed})
```

## Events and waking

A chat is a numbered list of events. `Events(ctx, after)` gives everything after a number and then goes on live; it reopens a lost connection by itself, without gaps or repeats. Store `Ref()` and the last number, and you can go on after a restart with `Client.Chat(ref)`. A wake may move the chat: `OnAddress` gives you the new reference to store.

A quiet chat falls asleep. An action (`Send`, `Start`, `Archive` and the others) wakes it by itself; reading does not:

```go
for {
	var failure error
	for event, err := range ch.Events(ctx, lastSeq) {
		if err != nil {
			failure = err
			break
		}
		handle(event)
		lastSeq = event.Seq // store it: the next reading goes on after it
	}
	switch {
	case failure == nil:
		return nil // the chat is closed, or ctx ended
	case errors.Is(failure, chat.ErrAsleep) || errors.Is(failure, chat.ErrUnreachable):
		if !somebodyIsReading() {
			return nil // let it sleep
		}
		if err := ch.Wake(ctx); err != nil {
			return err // chat.ErrNotFound: the chat is gone for good
		}
	default:
		return failure
	}
}
```

## Editing a module

Open the chat with `WithSource` and give it the archive; until then it takes no message. The archive is opaque to this protocol and carries the name of its format. Leave the values of secret variables out of it.

```go
ch, err := c.OpenChat(ctx, "person-1", client.OpenOptions{WithSource: true})
if err != nil {
	return err
}
source, err := client.FileSource(format, "module.zip")
if err != nil {
	return err
}
if err = ch.PutSource(ctx, source); err != nil {
	return err
}
return ch.Send(ctx, "Add a second task about sessions", "")
```

## Where the models come from

Cyber Brain takes its models from the default of its installation. A client may name another server for all its chats: a protocol (OpenAI or Anthropic), a public https address, an access key and the models.

```go
current, err := c.Inference(ctx) // what works now; never the key
if err != nil {
	return err
}
protocol, key := brainv2.InferenceProtocol_INFERENCE_PROTOCOL_ANTHROPIC, client.AccessKey(accessKey)
change := client.InferenceChange{
	Protocol: &protocol, BaseURL: new("https://models.example.com"), AccessKey: &key, Model: new("large-model"),
}
tried, err := c.CheckInference(ctx, change) // one short request to every model
if err != nil {
	return err // client.InferenceReasonOf says which field is wrong
}
for _, check := range tried.GetChecks() {
	if check.GetProblem() != 0 {
		return fmt.Errorf("%s: %s", check.GetModel(), check.GetProblem())
	}
}
_, err = c.SetInference(ctx, change, current.GetRevision())
return err // chat.ErrConflict: somebody else changed it meanwhile
```

- The access key is only written. A new address or protocol needs it again, so a stored key never goes to another server.
- A field you leave out stays as it is: change the key or the models alone. `ResetInference` goes back to the default.
- The change works within some seconds, also in chats that are open. An answer that has begun ends as it began.
- `GetRoleList` describes the roles that may have a model of their own: title, explanation, what stands in for the role without one, whether it needs pictures. Show what you get and depend on no key: a server adds and drops roles.
- A server without this setting answers `codes.Unimplemented` (`status.Code(err)`).

## Runs

A run lets Cyber Brain work through one task the way a participant does. The task stays yours: you prepare what it needs, give its text and files, and judge the answers. The right answer is never asked for.

```go
one, err := c.StartRun(ctx, "person-1", requestID) // the same request id gives the same run
if err != nil {
	return err // client.LimitOf: as many runs as there may be
}
defer func() { _, _ = one.End(context.WithoutCancel(ctx)) }() // a finished run still takes its place
if err = one.Start(ctx, "The text of the task"); err != nil { // PutFile before it, when there are files
	return err
}
for event, err := range one.Events(ctx, 0) {
	if err != nil {
		return err
	}
	payload, err := event.Decode()
	if err != nil {
		return err
	}
	switch v := payload.(type) {
	case *run.Answer:
		judgement := run.Rejected
		if isRight(v.Value) {
			judgement = run.Accepted
		}
		if err = one.Judge(ctx, v.Number, judgement); err != nil {
			return err
		}
	case *run.Result:
		fmt.Println(v.Verdict, v.Solved)
	}
}
return ctx.Err()
```

- A task with machines: give the run a WireGuard client of its own with `JoinNetwork(ctx, config)` before `Start`, and remove the client after the run. `chat.ErrNoNetwork` means that the network did not answer.
- A run may take minutes to come up; the first call waits for it. Nothing wakes a run that is over.
- Store `Ref()` and the last event number, and go on after a restart with `Client.Run(ref)`.
- `Result.CleanEnd` false means that something else than the task ended the run: do not count it.
- To check a module that a chat has built, solve its tasks with runs, collect each with a `run.Recorder` and give the reports to `Chat.Checked`: the chat explains them to the author and proposes a correction when the module needs one. A chat asks for such a check itself with the event `check_asked`; whether to make it is up to you.

## Errors

Compare with `errors.Is`. Calls that may succeed when repeated were already repeated with backoff before you see the error.

| Error of package `chat` | What to do |
|---|---|
| `ErrUnauthenticated` | the token or the certificate is refused: enroll with a new token |
| `ErrForbidden` | your client is revoked: ask whoever gave you the token |
| `ErrNotFound` | there is no such chat (any more): forget its reference |
| `ErrAsleep` | only from `Events`: `Wake` and read again |
| `ErrNotReady` | too early: no source yet, no agreed module to start, or no archive |
| `ErrBusy` | the chat is replying or building: send again after that |
| `ErrConflict` | the same id or source was sent before with other content, or the archive changed during the download |
| `ErrTooLarge`, `ErrUnsupportedFormat` | the input is refused; the limits are constants of `chat` |
| `ErrDigestMismatch` | the archive arrived damaged: throw it away and download it again |
| `ErrRateLimited` | a limit; `client.LimitOf` says which one |
| `ErrUnavailable`, `ErrUnreachable` | the service does not answer: try later, and check that your certificate has not expired |

```go
_, err := c.OpenChat(ctx, "person-1", client.OpenOptions{})
switch limit, most := client.LimitOf(err); limit {
case chat.LimitChats:
	fmt.Printf("you have %d chats: close one\n", most)
case chat.LimitAwake:
	fmt.Printf("%d chats are awake: close one or wait until one sleeps\n", most)
case chat.LimitDisk:
	fmt.Println("no room for another chat now")
}
```

## Testing your code

`braintest` speaks the real protocol over real TLS, so your code runs unchanged. It can also put a chat to sleep, move it, break streams and downloads, and refuse calls.

```go
func TestYourCode(t *testing.T) {
	ctx := t.Context()
	brain := braintest.Start(t) // stops with the test
	credentials, err := client.Enroll(ctx, client.EnrollConfig{
		ControllerAddress: brain.ControllerAddress, CAPEM: brain.CAPEM, Token: brain.Token,
	})
	if err != nil {
		t.Fatal(err)
	}
	c, err := client.New(client.Config{ControllerAddress: brain.ControllerAddress, Credentials: credentials})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()

	// Your code opens a chat and says something.
	ch, err := c.OpenChat(ctx, "person-1", client.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err = ch.Send(ctx, "a module", ""); err != nil {
		t.Fatal(err)
	}

	// The test sees what the chat was told, and plays its answers.
	if state, _ := brain.Chat(ch.Ref().ID); state.Messages[0].Text != "a module" {
		t.Fatalf("%+v", state)
	}
	if err = brain.SetArchive(ch.Ref().ID, "module.zip", "example/1", []byte("the archive")); err != nil {
		t.Fatal(err)
	}
	brain.Sleep(ch.Ref().ID) // the next action has to wake it
	archive, err := ch.Archive(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = archive.Close() }()
	if data, err := io.ReadAll(archive); err != nil || string(data) != "the archive" {
		t.Fatalf("%q %v", data, err)
	}
}
```

## What to expect from the server

- A quiet chat falls asleep, and after a longer time it is removed for good with everything said in it. `ChatRef.RemoveAt` says when; every use moves the date. `ListChats` gives the dates of now.
- Opening or waking a chat may take a while. The client waits up to `Config.WakeTimeout` (2 minutes); your context ends the wait earlier.
- Creation statistics (`ListCreationEvents`) are kept for a limited time; `gap` in the answer says that some were missed.
- `ServerState` gives the version, the limits of the installation and how much of them is used.
- New event types and fields may appear at any time. Ignore what you do not know.

## The protocol without Go

| File | What it describes |
|---|---|
| [controller.proto](proto/cybericebox/brain/v2/controller.proto) | gRPC: certificates, opening, waking and closing chats |
| [inference.proto](proto/cybericebox/brain/v2/inference.proto) | gRPC, the same address: where the models come from |
| [runs.proto](proto/cybericebox/brain/v2/runs.proto) | gRPC, the same address: making and removing runs |
| [state.proto](proto/cybericebox/brain/v2/state.proto) | gRPC, the same address: version, limits and their use |
| [statistics.proto](proto/cybericebox/brain/v2/statistics.proto) | gRPC, the same address: what creating modules took, in counts |
| [chat.openapi.yaml](api/chat.openapi.yaml) | HTTP and server-sent events: one chat, at the address the controller answered |
| [run.openapi.yaml](api/run.openapi.yaml) | the same for one run |

## Develop

Tools are pinned with [mise](https://mise.jdx.dev): `mise install`, then `mise run check` (build, lint, tests, and the generated code is current). After a change of a `.proto`: `mise run generate`. The Go code of this README is compiled: change it in the examples and here together.

Apache License 2.0.
