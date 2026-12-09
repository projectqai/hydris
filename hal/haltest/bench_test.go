package haltest_test

import (
	"fmt"
	"image"
	"testing"
	"time"

	"github.com/projectqai/hydris/hal"
	"github.com/projectqai/hydris/hal/haltest"
)

// What hal's encoders and decoders cost a picture, through the adapters
// hydris calls: H264 of a moving test pattern, encoded and decoded again.
func BenchmarkH264(b *testing.B) {
	for _, size := range [][2]int{{1280, 720}, {1920, 1080}} {
		w, h := size[0], size[1]
		for _, name := range hal.VideoEncoderNames("h264") {
			b.Run(fmt.Sprintf("%s/%dx%d", name, w, h), func(b *testing.B) {
				enc, err := hal.OpenVideoEncoderFrom(name, "h264", hal.VideoEncoderOptions{Width: w, Height: h, FPS: 30})
				if err != nil {
					b.Skip(err)
				}
				defer enc.Close()
				dec, err := hal.OpenVideoDecoder("h264")
				if err != nil {
					b.Skip(err)
				}
				defer dec.Close()
				pics := make([]*image.YCbCr, 8)
				for i := range pics {
					pics[i] = haltest.TestPicture(w, h, i)
				}
				var encT, decT time.Duration
				t0 := time.Now()
				b.ReportAllocs()
				b.ResetTimer()
				for i := 0; b.Loop(); i++ {
					s := time.Now()
					us, err := enc.Encode(pics[i%8], t0.Add(time.Duration(i)*time.Second/30), false)
					encT += time.Since(s)
					if err != nil {
						b.Fatal(err)
					}
					for _, u := range us {
						s := time.Now()
						if _, err := dec.Decode(u.AU); err != nil {
							b.Fatal(err)
						}
						decT += time.Since(s)
					}
				}
				b.ReportMetric(float64(encT.Microseconds())/float64(b.N), "enc-µs/pic")
				b.ReportMetric(float64(decT.Microseconds())/float64(b.N), "dec-µs/pic")
			})
		}
	}
}

// What the patent-free encoders cost a picture: VP8 and VP9, which the
// mediaserver sends when the node has no H264 encoder.
func BenchmarkVPX(b *testing.B) {
	for _, codec := range []string{"vp8", "vp9"} {
		for _, size := range [][2]int{{1280, 720}, {1920, 1080}} {
			w, h := size[0], size[1]
			for _, name := range hal.VideoEncoderNames(codec) {
				b.Run(fmt.Sprintf("%s/%s/%dx%d", codec, name, w, h), func(b *testing.B) {
					enc, err := hal.OpenVideoEncoderFrom(name, codec, hal.VideoEncoderOptions{Width: w, Height: h, FPS: 30, Bitrate: 4_000_000})
					if err != nil {
						b.Skip(err)
					}
					defer enc.Close()
					pics := make([]*image.YCbCr, 8)
					for i := range pics {
						pics[i] = haltest.TestPicture(w, h, i)
					}
					t0 := time.Now()
					var bytes int
					b.ReportAllocs()
					b.ResetTimer()
					for i := 0; b.Loop(); i++ {
						us, err := enc.Encode(pics[i%8], t0.Add(time.Duration(i)*time.Second/30), false)
						if err != nil {
							b.Fatal(err)
						}
						for _, u := range us {
							bytes += len(u.AU)
						}
					}
					b.ReportMetric(float64(b.Elapsed().Microseconds())/float64(b.N), "enc-µs/pic")
					b.ReportMetric(float64(bytes*8)*30/float64(b.N)/1e6, "Mbit/s")
				})
			}
		}
	}
}
