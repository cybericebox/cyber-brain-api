package main

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/cybericebox/cyber-brain-api/braintest"
	"github.com/cybericebox/cyber-brain-api/chat"
	"github.com/cybericebox/cyber-brain-api/client"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// The program goes from the token to the archive, and the second time from the stored credentials, which are due by then.
func TestTheProgram(t *testing.T) {
	brain := braintest.Start(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	dir := t.TempDir()
	cfg := config{
		address: brain.ControllerAddress, token: brain.Token, caFile: filepath.Join(dir, "ca.pem"),
		credentialsFile: filepath.Join(dir, "credentials.json"), out: filepath.Join(dir, "module.zip"), wish: "a module",
	}
	must(t, os.WriteFile(cfg.caFile, brain.CAPEM, 0o600))
	brain.SetCertificateLifetime(12 * time.Second)

	var first client.Credentials
	for round := range 2 {
		if round == 1 {
			for due := false; !due; time.Sleep(50 * time.Millisecond) {
				var err error
				due, err = first.RenewDue(time.Now())
				must(t, err)
			}
			brain.SetCertificateLifetime(time.Hour)
		}
		done := make(chan error, 1)
		go func() { done <- run(ctx, cfg, strings.NewReader("")) }()
		id := opened(ctx, t, brain, cfg)
		_, err := brain.Emit(id, chat.TypeStatus, chat.Status{Status: chat.StatusReady})
		must(t, err)
		for started := false; !started; time.Sleep(10 * time.Millisecond) {
			state, _ := brain.Chat(id)
			started = state.Starts == 1
			must(t, ctx.Err())
		}
		must(t, brain.SetArchive(id, "x.zip", "example/1", []byte("finished module")))
		must(t, <-done)
		data, err := os.ReadFile(cfg.out)
		must(t, err)
		state, _ := brain.Chat(id)
		if string(data) != "finished module" || !state.Closed || state.Messages[0].Text != cfg.wish {
			t.Fatalf("%q %+v", data, state)
		}
		must(t, os.Remove(cfg.out))
		now, err := load(cfg.credentialsFile)
		must(t, err)
		if round == 1 && string(now.CertificatePEM) == string(first.CertificatePEM) {
			t.Fatal("the credentials were due and were not renewed")
		}
		first = now
	}
}

// opened waits for the chat of the program and its first message.
func opened(ctx context.Context, t *testing.T, brain *braintest.Brain, cfg config) string {
	t.Helper()
	for ; ; time.Sleep(10 * time.Millisecond) {
		must(t, ctx.Err())
		credentials, err := load(cfg.credentialsFile)
		if err != nil {
			continue // not enrolled yet
		}
		c, err := client.New(client.Config{ControllerAddress: cfg.address, Credentials: credentials})
		must(t, err)
		list, err := c.ListChats(ctx, "person-1")
		_ = c.Close()
		must(t, err)
		if len(list) == 1 {
			if state, _ := brain.Chat(list[0].ID); len(state.Messages) == 1 {
				return state.ID
			}
		}
	}
}

// Every Go block of the README is code that is compiled here, so the README cannot fall behind.
func TestTheReadmeShowsCompiledCode(t *testing.T) {
	const root = "../../"
	readme, err := os.ReadFile(root + "README.md")
	must(t, err)
	var compiled strings.Builder
	for _, path := range []string{
		"examples/module/main.go", "examples/solve/solve.go", "client/example_test.go", "chat/example_test.go", "braintest/example_test.go",
	} {
		source, err := os.ReadFile(root + path)
		must(t, err)
		compiled.WriteString(flat(string(source)))
	}
	blocks := regexp.MustCompile("(?s)```go\n(.*?)```").FindAllStringSubmatch(string(readme), -1)
	if len(blocks) == 0 {
		t.Fatal("no Go in the README")
	}
	for _, block := range blocks {
		if !strings.Contains(compiled.String(), flat(block[1])) {
			t.Errorf("not in the examples as it is:\n%s", block[1])
		}
	}
}

// flat drops the indentation.
func flat(source string) string {
	var out strings.Builder
	for line := range strings.Lines(source) {
		out.WriteString(strings.TrimSpace(line) + "\n")
	}
	return out.String()
}
