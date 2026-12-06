package natsx

import (
	"errors"
	"fmt"
	"strings"
	"unicode"
)

// ErrInvalidToken marks a name that cannot be one token of a NATS subject.
// Stream, consumer, server, account and endpoint names are joined into
// $JS.API.* and $SYS.REQ.* subjects, so a '.' or a wildcard in one of them
// would address a different subject than the caller named.
var ErrInvalidToken = errors.New("invalid subject token")

// ValidToken reports whether v can stand as one token of a NATS subject:
// it must not be empty and must hold no '.', '*', '>' or whitespace. kind
// names the value in the error ("stream", "consumer", …). A leading '-' is
// allowed: the operations commands delete consumers whose names start
// with one.
func ValidToken(kind, v string) error {
	if v == "" {
		return fmt.Errorf("%w: %s name is empty", ErrInvalidToken, kind)
	}
	if strings.ContainsFunc(v, func(r rune) bool {
		return r == '.' || r == '*' || r == '>' || unicode.IsSpace(r)
	}) {
		return fmt.Errorf("%w: %s name %q must not contain '.', '*', '>' or whitespace", ErrInvalidToken, kind, v)
	}
	return nil
}

// validStreamConsumer checks a stream and a consumer name together.
func validStreamConsumer(stream, consumer string) error {
	return errors.Join(ValidToken("stream", stream), ValidToken("consumer", consumer))
}
