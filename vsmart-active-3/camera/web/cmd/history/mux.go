// The phone sends complete H.264 access units and raw AAC frames timestamped
// with elapsed realtime. Wall time is only used for the history index.
package main

import (
	"bytes"
	"encoding/binary"
	"errors"
	"github.com/Eyevinn/mp4ff/aac"
	"github.com/Eyevinn/mp4ff/avc"
	"github.com/Eyevinn/mp4ff/mp4"
	"io"
	"time"
)

type unit struct {
	at   int64
	data []byte
	key  bool
}
type clip struct {
	start        int64
	wall         int64
	angle        byte
	fast         bool
	sps, pps     [][]byte
	video, audio []unit
	size         int
}
type stream struct {
	sps, pps [][]byte
	current  *clip
	before   []unit
	emit     func(*clip, int64) error
	first    bool
}

func (s *stream) finish(end int64) error {
	c := s.current
	s.current = nil
	if c == nil || len(c.video) < 2 || end-c.start < 1000000 {
		return nil
	}
	return s.emit(c, end)
}

func (s *stream) closeClip() error {
	if c := s.current; c != nil && len(c.video) > 0 {
		v := c.video
		step := int64(500000)
		if len(v) > 1 {
			step = min(1000000, v[len(v)-1].at-v[len(v)-2].at)
		}
		return s.finish(v[len(v)-1].at + step)
	}
	return nil
}

func (s *stream) accept(data []byte, now time.Time) error {
	for len(data) > 0 {
		if len(data) < 13 {
			return io.ErrUnexpectedEOF
		}
		kind := data[0]
		pts := int64(binary.BigEndian.Uint64(data[1:]))
		n := int(binary.BigEndian.Uint32(data[9:]))
		if n == 0 || n > len(data)-13 || pts < 0 || kind > 7 {
			return errors.New("invalid archive packet")
		}
		sample := data[13 : 13+n : 13+n]
		data = data[13+n:]
		if kind == 3 {
			u := unit{pts, sample, true}
			if c := s.current; c != nil && pts >= c.start && (len(c.audio) == 0 || pts > c.audio[len(c.audio)-1].at) {
				c.audio = append(c.audio, u)
				c.size += n
			}
			s.before = append(s.before, u)
			if len(s.before) > 35 {
				s.before = s.before[1:]
			}
			continue
		}
		key := kind != 2
		if key {
			a, b := avc.GetParameterSetsFromByteStream(sample)
			if len(a) > 0 && len(b) > 0 {
				s.sps, s.pps = a, b
			}
		}
		if kind == 0 || len(s.sps) == 0 || len(s.pps) == 0 {
			continue
		}
		angle := byte(0)
		if kind >= 4 {
			angle = kind - 4
		}
		if c := s.current; c != nil {
			last := c.video[len(c.video)-1].at
			if pts <= last || pts-last > 3500000 || c.size > 24<<20 {
				if err := s.closeClip(); err != nil {
					return err
				}
			} else if key && (pts-c.start >= 60000000 || (!s.first && pts-c.start >= 10000000) || kind != c.videoKind() || angle != c.angle || !bytes.Equal(c.sps[0], s.sps[0])) {
				if err := s.finish(pts); err != nil {
					return err
				}
				s.first = true
			}
		}
		if s.current == nil {
			if !key {
				continue
			}
			c := &clip{start: pts, wall: now.UnixMilli(), angle: angle, sps: s.sps, pps: s.pps}
			if kind >= 4 {
				c.fast = true
			}
			for _, u := range s.before {
				if u.at >= pts && u.at-pts < 2000000 {
					c.audio = append(c.audio, u)
				}
			}
			s.current = c
		}
		nal := avc.ConvertByteStreamToNaluSample(bytes.Clone(sample))
		if len(nal) == 0 {
			return errors.New("invalid AVC")
		}
		s.current.video = append(s.current.video, unit{pts, nal, key})
		s.current.size += n
	}
	return nil
}
func (c *clip) videoKind() byte {
	if c.fast {
		return 4 + c.angle
	}
	return 1
}

// Construct indexed, fast-start MP4 so browsers can use HTTP Range requests
// to seek without downloading older video. No media goes to a temporary volume.
func (c *clip) encode(out io.Writer, end int64) error {
	init := mp4.CreateEmptyInit()
	v := init.AddEmptyTrack(1000000, "video", "und")
	if err := v.SetAVCDescriptor("avc1", c.sps, c.pps, true); err != nil {
		return err
	}
	switch c.angle {
	case 1:
		v.Tkhd.Matrix = [9]int32{0, 65536, 0, -65536, 0, 0, 720 << 16, 0, 1 << 30}
	case 2:
		v.Tkhd.Matrix = [9]int32{-65536, 0, 0, 0, -65536, 0, 1280 << 16, 720 << 16, 1 << 30}
	case 3:
		v.Tkhd.Matrix = [9]int32{0, -65536, 0, 65536, 0, 0, 0, 1280 << 16, 1 << 30}
	}
	ids := []uint32{1}
	for len(c.audio) > 0 && c.audio[len(c.audio)-1].at >= end {
		c.audio = c.audio[:len(c.audio)-1]
	}
	if len(c.audio) > 0 {
		ids = append(ids, 2)
		a := init.AddEmptyTrack(16000, "audio", "und")
		if err := a.SetAACDescriptorWithChannelConfig(aac.AAClc, 1, 16000); err != nil {
			return err
		}
	}
	frag, err := mp4.CreateMultiTrackFragment(1, ids)
	if err != nil {
		return err
	}
	for _, id := range ids {
		units, scale := c.video, int64(1000000)
		if id == 2 {
			units, scale = c.audio, 16000
		}
		ticks := func(t int64) int64 { return (t - c.start) * scale / 1000000 }
		for j, u := range units {
			next := end
			if j+1 < len(units) {
				next = units[j+1].at
			}
			dur := ticks(next) - ticks(u.at)
			if dur <= 0 || dur > 4*scale {
				return errors.New("invalid sample timing")
			}
			flags := mp4.NonSyncSampleFlags
			if u.key {
				flags = mp4.SyncSampleFlags
			}
			sample := mp4.FullSample{Sample: mp4.NewSample(flags, uint32(dur), uint32(len(u.data)), 0), DecodeTime: uint64(ticks(u.at)), Data: u.data}
			if err = frag.AddFullSampleToTrack(sample, id); err != nil {
				return err
			}
		}
	}
	var buf bytes.Buffer
	if err = init.Encode(&buf); err != nil {
		return err
	}
	if err = frag.Encode(&buf); err != nil {
		return err
	}
	reader := bytes.NewReader(buf.Bytes())
	file, err := mp4.DecodeFile(reader, mp4.WithDecodeMode(mp4.DecModeLazyMdat))
	if err != nil {
		return err
	}
	return mp4.Defragment(file, reader, out)
}
