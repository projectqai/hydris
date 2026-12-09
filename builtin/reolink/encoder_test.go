package reolink

import "testing"

// Main-stream options as reported by real cameras (GetEnc range).
var (
	// E1 Zoom on newer firmware: 4K only as H265.
	options4K = []encOption{
		{Size: "3840*2160", Width: 3840, Height: 2160, VTypes: []string{"h265"}},
		{Size: "2560*1440", Width: 2560, Height: 1440, VTypes: []string{"h264"}},
		{Size: "2304*1296", Width: 2304, Height: 1296, VTypes: []string{"h264"}},
	}
	// E1 Zoom on older firmware: H264 only.
	options5MP = []encOption{
		{Size: "2560*1920", Width: 2560, Height: 1920, VTypes: []string{"h264"}},
		{Size: "2560*1440", Width: 2560, Height: 1440, VTypes: []string{"h264"}},
		{Size: "2048*1536", Width: 2048, Height: 1536, VTypes: []string{"h264"}},
	}
)

func TestPickMainStream(t *testing.T) {
	for _, tc := range []struct {
		name    string
		options []encOption
		mode    string
		size    string
		vType   string
	}{
		{"compatible avoids H265", options4K, mainStreamCompatible, "2560*1440", "h264"},
		{"max takes 4K H265", options4K, mainStreamMax, "3840*2160", "h265"},
		{"compatible on H264-only camera", options5MP, mainStreamCompatible, "2560*1920", "h264"},
		{"max on H264-only camera", options5MP, mainStreamMax, "2560*1920", "h264"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opt, vType, ok := pickMainStream(tc.options, tc.mode)
			if !ok || opt.Size != tc.size || vType != tc.vType {
				t.Fatalf("got %q %q %v, want %q %q", opt.Size, vType, ok, tc.size, tc.vType)
			}
		})
	}

	if _, _, ok := pickMainStream([]encOption{{Size: "3840*2160", Width: 3840, Height: 2160, VTypes: []string{"h265"}}}, mainStreamCompatible); ok {
		t.Fatal("compatible must fail when no H264 is offered")
	}
}

func TestClosestAllowed(t *testing.T) {
	allowed := []int{20, 18, 16, 15, 12, 10}
	for want, exp := range map[int]int{20: 20, 25: 20, 17: 16, 5: 10} {
		if got := closestAllowed(want, allowed); got != exp {
			t.Errorf("closestAllowed(%d) = %d, want %d", want, got, exp)
		}
	}
	if got := closestAllowed(7, nil); got != 7 {
		t.Errorf("no list: got %d", got)
	}
}

func TestStringList(t *testing.T) {
	if got := stringList("h264"); len(got) != 1 || got[0] != "h264" {
		t.Errorf("string form: %v", got)
	}
	if got := stringList([]any{"h265", "h264"}); len(got) != 2 {
		t.Errorf("list form: %v", got)
	}
}
