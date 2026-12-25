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
