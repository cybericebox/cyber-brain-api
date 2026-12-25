package chat_test

import (
	"crypto/sha256"
	"os"
	"strings"
	"testing"

	"github.com/cybericebox/cyber-brain-api/chat"
)

// The description of the HTTP API and the Go names must not drift apart.
func TestTheDescriptionNamesEverything(t *testing.T) {
	raw, err := os.ReadFile("../api/chat.openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	for _, typ := range []chat.Type{
		chat.TypeStatus, chat.TypeMessage, chat.TypeDelta, chat.TypeMessageEnd, chat.TypeSpec, chat.TypePlan, chat.TypeStep,
		chat.TypeLog, chat.TypeRun, chat.TypeAction, chat.TypeMeasure, chat.TypeArchive, chat.TypeAttachments, chat.TypeSaved,
		chat.TypeSaveFailed, chat.TypeError,
	} {
		if !strings.Contains(text, "title: "+string(typ)+"\n") {
			t.Errorf("the event %s is not described", typ)
		}
	}
	for _, code := range []chat.Code{
		chat.CodeBadRequest, chat.CodeUnauthenticated, chat.CodeForbidden, chat.CodeNotFound, chat.CodeAsleep, chat.CodeNotReady, chat.CodeBusy,
		chat.CodeConflict, chat.CodeGone, chat.CodeTooLarge, chat.CodeUnsupportedFormat, chat.CodeDigestMismatch,
		chat.CodeRateLimited, chat.CodeInternal, chat.CodeUnavailable,
	} {
		if !strings.Contains(text, "| "+string(code)+" |") {
			t.Errorf("the error %s is not described", code)
		}
	}
	for _, header := range []string{chat.HeaderSubject, chat.HeaderArchiveFormat, chat.HeaderContentDigest, chat.HeaderReprDigest} {
		if !strings.Contains(text, header) {
			t.Errorf("the header %s is not described", header)
		}
	}
}

func TestDigest(t *testing.T) {
	sum := sha256.Sum256([]byte("x"))
	got, err := chat.ParseDigest(chat.FormatDigest(sum))
	if err != nil || got != sum {
		t.Fatal(got, err)
	}
	for _, bad := range []string{"", "sha-256=::", "md5=:AA==:"} {
		if _, err = chat.ParseDigest(bad); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
}
