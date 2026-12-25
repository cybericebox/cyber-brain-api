package chat

import (
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"regexp"
	"strings"
	"time"
)

// BasePath is what comes before the chat id in every path of the chat API.
const BasePath = "/v2/chats/"

// The headers of the chat API.
const (
	// HeaderSubject carries the pseudonym of the person the client acts for.
	HeaderSubject = "X-Cib-Subject"
	// HeaderArchiveFormat names the format of a module archive.
	HeaderArchiveFormat = "X-Cib-Archive-Format"
	// HeaderContentDigest is the RFC 9530 digest of the content of a message: of a source, which is sent whole.
	HeaderContentDigest = "Content-Digest"
	// HeaderReprDigest is the RFC 9530 digest of a whole file, also in an answer that carries a part of it.
	HeaderReprDigest = "Repr-Digest"
)

// The limits of the API.
const (
	MaxMessageBytes    = 16 << 10
	MaxAttachments     = 10
	MaxAttachmentBytes = 15 << 20
	// MaxSourceBytes bounds the module a chat is given: it comes without device images.
	MaxSourceBytes = 512 << 20
	// MaxFiguresBytes bounds the figures about the module to edit.
	MaxFiguresBytes = 64 << 10
	// MaxArchiveBytes bounds the finished module: up to 1 GiB of it and 10 GiB of device images.
	MaxArchiveBytes = 11 << 30
	// MaxEventBytes bounds one line of the event stream.
	MaxEventBytes = 1 << 20
)

const (
	// HeartbeatInterval is how often a server sends a comment line on a quiet event stream.
	HeartbeatInterval = 25 * time.Second
	// IdleTimeout is how long a client waits for any line before it takes the stream for dead.
	IdleTimeout = 90 * time.Second
)

// WakeTimeout is how long a client waits, by default, for a chat that is being opened or woken.
const WakeTimeout = 2 * time.Minute

var idPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._~-]{0,127}$`)

// ValidID says s may be the id of a chat or of an attachment: it cannot reach another path.
func ValidID(s string) bool { return idPattern.MatchString(s) }

const digestPrefix, digestSuffix = "sha-256=:", ":"

// FormatDigest is the Content-Digest value of a SHA-256 sum.
func FormatDigest(sum [sha256.Size]byte) string {
	return digestPrefix + base64.StdEncoding.EncodeToString(sum[:]) + digestSuffix
}

// ParseDigest reads a value of FormatDigest.
func ParseDigest(value string) (sum [sha256.Size]byte, err error) {
	encoded, ok := strings.CutPrefix(value, digestPrefix)
	if ok {
		encoded, ok = strings.CutSuffix(encoded, digestSuffix)
	}
	raw, decodeErr := base64.StdEncoding.DecodeString(encoded)
	if !ok || decodeErr != nil || len(raw) != sha256.Size {
		return sum, errors.New("chat: not a sha-256 Content-Digest")
	}
	copy(sum[:], raw)
	return sum, nil
}

// MessageRequest is the body of POST messages.
type MessageRequest struct {
	Text      string `json:"text"`
	MessageID string `json:"message_id"`
}

// SaveRequest is the body of POST save.
type SaveRequest struct {
	ExerciseID string `json:"exercise_id"`
}

// SaveFailure is the body of POST save_failed and of the save_failed event.
type SaveFailure struct {
	Code    string         `json:"code"`
	Message string         `json:"message,omitempty"`
	Context map[string]any `json:"context,omitempty"`
}
