package audio

import (
	"bytes"
	"encoding/binary"
	"errors"
	"sort"
)

// The voice model returns one MP3 per paragraph. A Joiner strings them into a
// single file, counting samples as it goes so it knows exactly when each one
// starts, and puts a Xing header at the front so players know the length and
// can seek. MP3 frames are independent enough that this needs no re-encoding.

type frameHeader struct {
	version    int // 3 MPEG-1, 2 MPEG-2, 0 MPEG-2.5
	bitrate    int // index
	sampleRate int // index
	padding    int
	b3         byte // channel mode and the rest
}

var (
	layer3Kbps = map[bool][16]int{ // by whether it's MPEG-1
		true:  {0, 32, 40, 48, 56, 64, 80, 96, 112, 128, 160, 192, 224, 256, 320, 0},
		false: {0, 8, 16, 24, 32, 40, 48, 56, 64, 80, 96, 112, 128, 144, 160, 0},
	}
	sampleRates = map[int][3]int{3: {44100, 48000, 32000}, 2: {22050, 24000, 16000}, 0: {11025, 12000, 8000}}
)

func parseHeader(b []byte) (frameHeader, bool) {
	if len(b) < 4 || b[0] != 0xFF || b[1]&0xE0 != 0xE0 {
		return frameHeader{}, false
	}
	h := frameHeader{version: int(b[1]>>3) & 3, bitrate: int(b[2] >> 4), sampleRate: int(b[2]>>2) & 3, padding: int(b[2]>>1) & 1, b3: b[3]}
	layer := int(b[1]>>1) & 3
	if h.version == 1 || layer != 1 || h.bitrate == 0 || h.bitrate == 15 || h.sampleRate == 3 {
		return frameHeader{}, false
	}
	return h, true
}

func (h frameHeader) mpeg1() bool { return h.version == 3 }
func (h frameHeader) rate() int   { return sampleRates[h.version][h.sampleRate] }
func (h frameHeader) mono() bool  { return h.b3>>6 == 3 }

func (h frameHeader) samples() int {
	if h.mpeg1() {
		return 1152
	}
	return 576
}

func (h frameHeader) length() int {
	kbps := layer3Kbps[h.mpeg1()][h.bitrate]
	return h.samples()/8*kbps*1000/h.rate() + h.padding
}

// sideInfo is the size of the data after the header, where a Xing tag goes.
func (h frameHeader) sideInfo() int {
	switch {
	case h.mpeg1() && h.mono():
		return 17
	case h.mpeg1():
		return 32
	case h.mono():
		return 9
	}
	return 17
}

// isTag reports whether a frame is a Xing, Info or VBRI header rather than sound.
func isTag(frame []byte, h frameHeader) bool {
	at := 4 + h.sideInfo()
	if len(frame) >= at+4 {
		if tag := string(frame[at : at+4]); tag == "Xing" || tag == "Info" {
			return true
		}
	}
	return len(frame) >= 40 && string(frame[36:40]) == "VBRI"
}

// skipID3 returns where the sound starts after any ID3v2 tag.
func skipID3(b []byte) int {
	if len(b) < 10 || string(b[:3]) != "ID3" {
		return 0
	}
	size := int(b[6]&0x7F)<<21 | int(b[7]&0x7F)<<14 | int(b[8]&0x7F)<<7 | int(b[9]&0x7F)
	end := 10 + size
	if b[5]&0x10 != 0 { // a footer
		end += 10
	}
	return min(end, len(b))
}

type Joiner struct {
	buf     bytes.Buffer
	first   frameHeader
	starts  []int // each frame's offset in buf
	samples []int // samples before each frame
	total   int   // samples so far
}

var errMixed = errors.New("the recordings don't share a format")

// Add appends one recording and returns when it starts, in seconds.
func (j *Joiner) Add(mp3 []byte) (start float64, err error) {
	if len(j.starts) > 0 {
		start = float64(j.total) / float64(j.first.rate())
	}
	b := mp3[skipID3(mp3):]
	if len(b) >= 128 && string(b[len(b)-128:len(b)-125]) == "TAG" { // ID3v1
		b = b[:len(b)-128]
	}
	added, firstFrame := 0, true
	for i := 0; i+4 <= len(b); {
		h, ok := parseHeader(b[i:])
		if !ok {
			i++ // not a frame: look for the next one
			continue
		}
		n := h.length()
		if i+n > len(b) {
			break // cut off
		}
		frame := b[i : i+n]
		i += n
		if firstFrame && isTag(frame, h) {
			firstFrame = false
			continue
		}
		firstFrame = false
		if len(j.starts) == 0 {
			j.first = h
		} else if h.version != j.first.version || h.sampleRate != j.first.sampleRate {
			return 0, errMixed
		}
		j.starts = append(j.starts, j.buf.Len())
		j.samples = append(j.samples, j.total)
		j.buf.Write(frame)
		j.total += h.samples()
		added++
	}
	if added == 0 {
		return 0, errors.New("the voice model sent no sound")
	}
	return start, nil
}

// Seconds is how long the joined recording lasts.
func (j *Joiner) Seconds() float64 {
	if len(j.starts) == 0 {
		return 0
	}
	return float64(j.total) / float64(j.first.rate())
}

// Bytes returns the finished file.
func (j *Joiner) Bytes() []byte {
	if len(j.starts) == 0 {
		return nil
	}
	tag := j.xing()
	return append(tag, j.buf.Bytes()...)
}

// xing makes a silent first frame that says how many frames follow, how many
// bytes, and where to seek to for each percent of the way through.
func (j *Joiner) xing() []byte {
	h := j.first
	h.padding = 0
	h.b3 &^= 0x30 // no mode extension
	need := 4 + h.sideInfo() + 4 + 4 + 4 + 4 + 100
	for h.bitrate = 1; h.bitrate < 15 && h.length() < need; h.bitrate++ {
	}
	frame := make([]byte, h.length())
	frame[0] = 0xFF
	frame[1] = 0xE0 | byte(h.version)<<3 | 1<<1 | 1 // layer III, no CRC
	frame[2] = byte(h.bitrate)<<4 | byte(h.sampleRate)<<2
	frame[3] = h.b3
	at := 4 + h.sideInfo()
	copy(frame[at:], "Xing")
	binary.BigEndian.PutUint32(frame[at+4:], 0x7) // frames, bytes and the table follow
	binary.BigEndian.PutUint32(frame[at+8:], uint32(len(j.starts)))
	total := len(frame) + j.buf.Len()
	binary.BigEndian.PutUint32(frame[at+12:], uint32(total))
	toc := frame[at+16 : at+116]
	for i := range toc {
		want := j.total * i / 100
		k := max(0, sort.SearchInts(j.samples, want+1)-1) // the frame playing at that moment
		toc[i] = byte(min(255, (len(frame)+j.starts[k])*256/total))
	}
	return frame
}
