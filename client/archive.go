package client

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"hash"
	"io"
	"mime"
	"net/http"
	"strings"

	"github.com/cybericebox/cyber-brain-api/chat"
)

// Archive is the finished module. A download that breaks goes on from where it stopped. Read it to the end: the last
// read fails with chat.ErrDigestMismatch when the bytes are not the ones the server announced. Close it.
type Archive struct {
	io.ReadCloser
	// Name is the file name the server proposes, as sent: clean it before you use it in a path.
	Name   string
	Format string
	// Size is -1 when the server did not say.
	Size int64
}

// Archive downloads the finished module. Before there is one the failure is chat.ErrNotReady. ctx bounds the whole
// download, the reads included.
func (ch *Chat) Archive(ctx context.Context) (*Archive, error) {
	resp, err := ch.do(ctx, call{method: http.MethodGet, path: "/archive", long: true})
	if err != nil {
		return nil, err
	}
	sum, err := chat.ParseDigest(resp.Header.Get(chat.HeaderReprDigest))
	if err != nil {
		_ = resp.Body.Close()
		return nil, fmt.Errorf("client: the archive has no digest: %w", err)
	}
	_, params, _ := mime.ParseMediaType(resp.Header.Get("Content-Disposition"))
	return &Archive{
		ReadCloser: &download{ch: ch, ctx: ctx, body: resp.Body, etag: resp.Header.Get("ETag"), size: resp.ContentLength,
			hash: sha256.New(), want: sum},
		Name: params["filename"], Format: resp.Header.Get(chat.HeaderArchiveFormat), Size: resp.ContentLength,
	}, nil
}

type download struct {
	ch   *Chat
	ctx  context.Context
	body io.ReadCloser
	// etag and size (-1: unknown) say what may be resumed.
	etag       string
	size, read int64
	// broken counts the resumes in a row that brought nothing.
	broken int
	hash   hash.Hash
	want   [sha256.Size]byte
}

func (d *download) Close() error { return d.body.Close() }

func (d *download) Read(p []byte) (int, error) {
	n, err := d.body.Read(p)
	d.hash.Write(p[:n])
	d.read += int64(n)
	if n > 0 {
		d.broken = 0
	}
	if d.read > chat.MaxArchiveBytes {
		return n, chat.ErrTooLarge
	}
	if err == nil {
		return n, nil
	}
	if errors.Is(err, io.EOF) && (d.size < 0 || d.read >= d.size) {
		if !bytes.Equal(d.hash.Sum(nil), d.want[:]) {
			return n, chat.ErrDigestMismatch
		}
		return n, io.EOF
	}
	if resumeErr := d.resume(err); resumeErr != nil {
		return n, resumeErr
	}
	return n, nil
}

// resume asks for the rest of the same file.
func (d *download) resume(cause error) error {
	d.broken++
	// Without a strong ETag there is no knowing that the rest belongs to what was read.
	if d.etag == "" || strings.HasPrefix(d.etag, "W/") || d.size < 0 || d.ctx.Err() != nil || d.broken >= d.ch.client.cfg.Retry.Attempts {
		return fmt.Errorf("%w: the download broke off: %w", chat.ErrUnreachable, cause)
	}
	_ = d.body.Close()
	resp, err := d.ch.do(d.ctx, call{
		method: http.MethodGet, path: "/archive", long: true,
		header: http.Header{"Range": {fmt.Sprintf("bytes=%d-", d.read)}, "If-Range": {d.etag}},
	})
	if err != nil {
		return err
	}
	d.body = resp.Body
	if resp.StatusCode != http.StatusPartialContent || !strings.HasPrefix(resp.Header.Get("Content-Range"), fmt.Sprintf("bytes %d-", d.read)) {
		return fmt.Errorf("client: the archive changed during the download: %w", chat.ErrConflict)
	}
	return nil
}
