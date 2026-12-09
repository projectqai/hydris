package camera

import (
	"context"
	"strings"
	"testing"
	"time"

	pb "github.com/projectqai/proto/go"
)

func TestRedactURL(t *testing.T) {
	for in, want := range map[string]string{
		"https://cam/cgi-bin/api.cgi?cmd=Snap&channel=0&user=admin&password=s3cret": "https://cam/cgi-bin/api.cgi?channel=0&cmd=Snap&password=xxxxx&user=admin",
		"rtsp://admin:s3cret@cam:554/h264":                                          "rtsp://admin:xxxxx@cam:554/h264",
		"http://cam/snap.jpg?token=abc123":                                          "http://cam/snap.jpg?token=xxxxx",
		"http://cam/snap.jpg":                                                       "http://cam/snap.jpg",
	} {
		if got := RedactURL(in); got != want {
			t.Errorf("%s: got %s want %s", in, got, want)
		}
	}
}

// A source's errors, which drivers log, do not carry the secrets of its URL.
func TestSourceErrorsKeepSecrets(t *testing.T) {
	for _, raw := range []string{
		"http://127.0.0.1:1/cgi-bin/api.cgi?cmd=Snap&user=admin&password=hunter2x",
		"http://admin:hunter2x@127.0.0.1:1/snap.jpg",
	} {
		src, err := NewSource(&pb.MediaStream{Url: raw, Protocol: pb.MediaStreamProtocol_MediaStreamProtocolImage}, "")
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		err = src.Run(ctx, func(Frame) {})
		cancel()
		if err == nil {
			t.Fatalf("%s: no error", raw)
		}
		if strings.Contains(err.Error(), "hunter2x") {
			t.Fatalf("secret in error: %v", err)
		}
	}
}
