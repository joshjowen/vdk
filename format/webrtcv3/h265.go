package webrtc

import (
	"time"

	"github.com/joshjowen/vdk/codec/h265parser"
	"github.com/pion/rtp"
	"github.com/pion/webrtc/v3"
)

// MimeTypeH265 is the WebRTC mime type for HEVC. pion/webrtc v3.2 has no built-in
// H265 payloader, so RTP packetization (RFC 7798) is done here and the packets are
// written on a TrackLocalStaticRTP.
const MimeTypeH265 = "video/H265"

const (
	h265PayloadType = 49 // local only; the answer uses the payload type from the browser's offer
	h265ClockRate   = 90000
	h265MTU         = 1200
	h265FUType      = 49
)

// H265 is registered with an empty fmtp line on purpose. pion only falls back to
// mime-only ("partial") codec matches when no codec at all matches exactly, and H264
// always matches exactly, so an H265 entry with pinned level/profile values would be
// silently dropped whenever the browser offers different ones. An empty fmtp matches any
// offered H265 line exactly and the answer echoes the browser's own parameters.

func registerH265(m *webrtc.MediaEngine) error {
	return m.RegisterCodec(webrtc.RTPCodecParameters{
		RTPCodecCapability: webrtc.RTPCodecCapability{
			MimeType:  MimeTypeH265,
			ClockRate: h265ClockRate,
			RTCPFeedback: []webrtc.RTCPFeedback{
				{Type: "goog-remb"}, {Type: "ccm", Parameter: "fir"}, {Type: "nack"}, {Type: "nack", Parameter: "pli"},
			},
		},
		PayloadType: h265PayloadType,
	}, webrtc.RTPCodecTypeVideo)
}

// h265Writer turns H.265 NAL units into RTP packets on a track.
type h265Writer struct {
	track   *webrtc.TrackLocalStaticRTP
	codec   h265parser.CodecData
	seq     uint16
	pending [][]byte // parameter sets / SEI / AUD waiting for the next slice
	hasPS   [3]bool  // VPS, SPS, PPS present in pending
}

func newH265Writer(track *webrtc.TrackLocalStaticRTP, codec h265parser.CodecData) *h265Writer {
	return &h265Writer{track: track, codec: codec}
}

func h265NALType(nal []byte) uint8 { return (nal[0] >> 1) & 0x3f }

// WriteNAL accepts one NAL unit (without start code). Non-slice NALs are held and sent
// together with the next slice so that one access unit ends in one RTP marker bit.
func (w *h265Writer) WriteNAL(nal []byte, ts time.Duration) error {
	if len(nal) < 3 {
		return nil
	}
	t := h265NALType(nal)
	if t >= 32 { // VPS/SPS/PPS/AUD/SEI/...
		switch t {
		case 32:
			w.hasPS[0] = true
		case 33:
			w.hasPS[1] = true
		case 34:
			w.hasPS[2] = true
		}
		w.pending = append(w.pending, nal)
		if len(w.pending) > 16 { // never grow unbounded on odd streams
			w.pending, w.hasPS = nil, [3]bool{}
		}
		return nil
	}
	nals := w.pending
	irap := t >= 16 && t <= 23
	if irap && !(w.hasPS[0] && w.hasPS[1] && w.hasPS[2]) && len(w.codec.RecordInfo.SPS) > 0 {
		// camera did not send parameter sets in band: add the ones from SDP
		nals = [][]byte{w.codec.VPS(), w.codec.SPS(), w.codec.PPS()}
	}
	nals = append(append([][]byte(nil), nals...), nal)
	w.pending, w.hasPS = nil, [3]bool{}
	return w.writeAU(nals, ts)
}

func (w *h265Writer) writeAU(nals [][]byte, ts time.Duration) error {
	var payloads [][]byte
	for _, n := range nals {
		payloads = append(payloads, h265Payloads(n, h265MTU)...)
	}
	rtpTS := uint32(int64(ts) * h265ClockRate / int64(time.Second))
	for i, p := range payloads {
		pkt := &rtp.Packet{
			Header: rtp.Header{
				Version:        2,
				Marker:         i == len(payloads)-1,
				SequenceNumber: w.seq,
				Timestamp:      rtpTS,
			},
			Payload: p,
		}
		w.seq++
		if err := w.track.WriteRTP(pkt); err != nil {
			return err
		}
	}
	return nil
}

// h265Payloads packetizes one NAL into a single NAL packet or fragmentation units (RFC 7798 4.4.3).
func h265Payloads(nal []byte, mtu int) [][]byte {
	if len(nal) <= mtu {
		return [][]byte{nal}
	}
	hdr0 := (nal[0] & 0x81) | (h265FUType << 1)
	hdr1 := nal[1]
	nalType := h265NALType(nal)
	data := nal[2:]
	max := mtu - 3
	var out [][]byte
	for first := true; len(data) > 0; first = false {
		n := len(data)
		if n > max {
			n = max
		}
		fu := nalType
		if first {
			fu |= 0x80
		}
		if n == len(data) {
			fu |= 0x40
		}
		p := make([]byte, 3+n)
		p[0], p[1], p[2] = hdr0, hdr1, fu
		copy(p[3:], data[:n])
		out = append(out, p)
		data = data[n:]
	}
	return out
}
