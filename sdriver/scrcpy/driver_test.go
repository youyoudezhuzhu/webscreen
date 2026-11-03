package scrcpy

import (
	"encoding/binary"
	"regexp"
	"strconv"
	"testing"
)

// TestNewSCIDFitsJavaPositiveInt is a regression test for a real-device bug:
// scrcpy 5.0.1 parses the session id with Java's
// `Integer.parseInt(scid, 16)`, which overflows for values > 0x7fffffff and
// aborts the whole session with:
//
//	[server] ERROR: For input string: "df2557ab" under radix 16
//
// newSCID() used to return any 32-bit random value, so roughly every second
// session attempt failed (InitDriver retries mask it into a flaky
// "sometimes the screen never starts").
func TestNewSCIDFitsJavaPositiveInt(t *testing.T) {
	const iterations = 20000
	hex8 := regexp.MustCompile(`^[0-9a-f]{8}$`)

	seen := make(map[string]struct{}, 64)
	for i := 0; i < iterations; i++ {
		scid := newSCID()
		if !hex8.MatchString(scid) {
			t.Fatalf("newSCID() = %q, want exactly 8 lowercase hex characters", scid)
		}
		v, err := strconv.ParseUint(scid, 16, 32)
		if err != nil {
			t.Fatalf("newSCID() = %q is not parseable as hex: %v", scid, err)
		}
		if v > 0x7FFFFFFF {
			t.Fatalf("newSCID() = %q (0x%x) exceeds 0x7fffffff: Java Integer.parseInt(scid, 16) throws NumberFormatException and scrcpy-server aborts", scid, v)
		}
		if len(seen) < 64 {
			seen[scid] = struct{}{}
		}
	}
	// It must stay random (a fixed value would collide when two devices or a
	// fast reconnect use the same abstract socket / reverse tunnel).
	if len(seen) < 32 {
		t.Fatalf("newSCID() produced only %d distinct values out of the first 64, expected random ids", len(seen))
	}
}

// TestReadScrcpyFrameHeader covers the 12-byte scrcpy frame header parser: the
// first byte carries the config/key-frame flags, the low 61 bits of the first
// 8 bytes are the PTS and the last 4 bytes are the packet size.
func TestReadScrcpyFrameHeader(t *testing.T) {
	const ptsValue = uint64(0x0123456789ABC)

	cases := []struct {
		name     string
		flags    byte
		wantCfg  bool
		wantKey  bool
		size     uint32
	}{
		{"plain frame", 0x00, false, false, 1234},
		{"config packet", 0x40, true, false, 64},
		{"key frame", 0x20, false, true, 40000},
		{"config key frame", 0x60, true, true, 9000},
	}
	for _, tc := range cases {
		var buf [12]byte
		ptsAndFlags := (uint64(tc.flags) << 56) | ptsValue
		binary.BigEndian.PutUint64(buf[0:8], ptsAndFlags)
		binary.BigEndian.PutUint32(buf[8:12], tc.size)

		var header ScrcpyFrameHeader
		if err := readScrcpyFrameHeader(buf[:], &header); err != nil {
			t.Fatalf("%s: readScrcpyFrameHeader: %v", tc.name, err)
		}
		if header.IsConfig != tc.wantCfg {
			t.Errorf("%s: IsConfig = %v, want %v", tc.name, header.IsConfig, tc.wantCfg)
		}
		if header.IsKeyFrame != tc.wantKey {
			t.Errorf("%s: IsKeyFrame = %v, want %v", tc.name, header.IsKeyFrame, tc.wantKey)
		}
		if header.PTS != ptsValue {
			t.Errorf("%s: PTS = %#x, want %#x (flags must not leak into the pts bits)", tc.name, header.PTS, ptsValue)
		}
		if header.Size != tc.size {
			t.Errorf("%s: Size = %d, want %d", tc.name, header.Size, tc.size)
		}
	}
}
