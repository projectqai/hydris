// Package haltest helps tests that need what the platform may lack.
package haltest

import (
	"os"
	"strings"
	"testing"

	"github.com/projectqai/hydris/hal"
)

// RequireDecoderEnv, set to 1, makes NeedVideoDecoder fail a test instead
// of skipping it: CI sets it where it installs a decoder, so that the tests
// of what decodes cannot pass by skipping.
const RequireDecoderEnv = "HYDRIS_REQUIRE_DECODER"

// NeedVideoDecoder skips t when this node cannot decode codec, or fails it
// when RequireDecoderEnv is set.
func NeedVideoDecoder(t testing.TB, codec string, why ...string) {
	t.Helper()
	err := hal.VideoDecoderAvailable(codec)
	if err == nil {
		return
	}
	reason := err.Error()
	if len(why) > 0 {
		reason = why[0] + ": " + reason
	}
	if os.Getenv(RequireDecoderEnv) == "1" {
		t.Fatalf("%s (%s=1)", reason, RequireDecoderEnv)
	}
	t.Skip(reason)
}

// NeedAnyVideoEncoder skips t when this node cannot encode any of codecs, or
// fails it when RequireDecoderEnv is set: where CI installs a codec
// library, it encodes as well as decodes.
func NeedAnyVideoEncoder(t testing.TB, codecs ...string) {
	t.Helper()
	var reasons []string
	for _, c := range codecs {
		err := hal.VideoEncoderAvailable(c)
		if err == nil {
			return
		}
		reasons = append(reasons, err.Error())
	}
	reason := strings.Join(reasons, "; ")
	if os.Getenv(RequireDecoderEnv) == "1" {
		t.Fatalf("%s (%s=1)", reason, RequireDecoderEnv)
	}
	t.Skip(reason)
}
