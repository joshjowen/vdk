package webrtc

import (
	"bytes"
	"encoding/base64"
	"testing"
	"time"

	"github.com/joshjowen/vdk/av"
	"github.com/joshjowen/vdk/codec/h265parser"
	"github.com/pion/webrtc/v3"
)

func TestH265Payloads(t *testing.T) {
	nal := append([]byte{19 << 1, 1}, bytes.Repeat([]byte{7}, 3000)...)
	ps := h265Payloads(nal, 1200)
	if len(ps) != 3 {
		t.Fatalf("got %d fragments", len(ps))
	}
	var re []byte
	for i, p := range ps {
		if len(p) > 1200 {
			t.Fatal("too big")
		}
		if (p[0]>>1)&0x3f != 49 || p[2]&0x3f != 19 {
			t.Fatal("bad FU header")
		}
		if (p[2]&0x80 != 0) != (i == 0) || (p[2]&0x40 != 0) != (i == len(ps)-1) {
			t.Fatal("bad S/E bits")
		}
		re = append(re, p[3:]...)
	}
	if !bytes.Equal(re, nal[2:]) {
		t.Fatal("payload mismatch")
	}
	if p := h265Payloads(nal[:100], 1200); len(p) != 1 || !bytes.Equal(p[0], nal[:100]) {
		t.Fatal("single NAL packet expected")
	}
}

// Loopback: a pion "browser" that offers H265 receives our packets through the Muxer.
func TestH265WebRTCLoopback(t *testing.T) {
	// browsers offer varying levels/profiles, and also offer H264 (which always matches exactly)
	for _, fmtp := range []string{"level-id=93;profile-id=1;tier-flag=0;tx-mode=SRST", "level-id=120;profile-id=1;tier-flag=0;tx-mode=SRST", "profile-id=2;level-id=153", ""} {
		t.Run(fmtp, func(t *testing.T) { testH265Loopback(t, fmtp) })
	}
}

func testH265Loopback(t *testing.T, browserFmtp string) {
	vps, sps, pps := testH265ParamSets()
	codec, err := h265parser.NewCodecDataFromVPSAndSPSAndPPS(vps, sps, pps)
	if err != nil {
		t.Fatal(err)
	}

	me := &webrtc.MediaEngine{}
	if err := me.RegisterDefaultCodecs(); err != nil {
		t.Fatal(err)
	}
	if err := me.RegisterCodec(webrtc.RTPCodecParameters{
		RTPCodecCapability: webrtc.RTPCodecCapability{MimeType: MimeTypeH265, ClockRate: h265ClockRate, SDPFmtpLine: browserFmtp},
		PayloadType:        126,
	}, webrtc.RTPCodecTypeVideo); err != nil {
		t.Fatal(err)
	}
	browser, err := webrtc.NewAPI(webrtc.WithMediaEngine(me)).NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	defer browser.Close()
	if _, err = browser.AddTransceiverFromKind(webrtc.RTPCodecTypeVideo, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionRecvonly}); err != nil {
		t.Fatal(err)
	}
	got := make(chan []byte, 100)
	browser.OnTrack(func(tr *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		if tr.Codec().MimeType != MimeTypeH265 {
			t.Errorf("negotiated %s", tr.Codec().MimeType)
		}
		for {
			p, _, err := tr.ReadRTP()
			if err != nil {
				return
			}
			got <- append([]byte{boolByte(p.Marker)}, p.Payload...)
		}
	})
	offer, err := browser.CreateOffer(nil)
	if err != nil {
		t.Fatal(err)
	}
	gather := webrtc.GatheringCompletePromise(browser)
	if err = browser.SetLocalDescription(offer); err != nil {
		t.Fatal(err)
	}
	<-gather

	m := NewMuxer(Options{})
	answer, err := m.WriteHeader([]av.CodecData{codec}, base64.StdEncoding.EncodeToString([]byte(browser.LocalDescription().SDP)))
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	ab, _ := base64.StdEncoding.DecodeString(answer)
	if err = browser.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeAnswer, SDP: string(ab)}); err != nil {
		t.Fatal(err)
	}

	idr := append([]byte{19 << 1, 1}, bytes.Repeat([]byte{9}, 2500)...)
	trail := append([]byte{1 << 1, 1}, bytes.Repeat([]byte{5}, 100)...)
	deadline := time.After(10 * time.Second)
	tick := time.NewTicker(40 * time.Millisecond)
	defer tick.Stop()
	var sawFU, sawMarker, sawParams bool
	var ts time.Duration
	for !(sawFU && sawMarker && sawParams) {
		select {
		case <-deadline:
			t.Fatalf("timeout: FU=%v marker=%v params=%v", sawFU, sawMarker, sawParams)
		case p := <-got:
			typ := (p[1] >> 1) & 0x3f
			sawFU = sawFU || typ == 49
			sawParams = sawParams || typ == 32
			sawMarker = sawMarker || p[0] == 1
		case <-tick.C:
			ts += 40 * time.Millisecond
			for _, n := range [][]byte{idr, trail} {
				data := append([]byte{0, 0, 0, 0}, n...)
				data[3] = 0
				l := len(n)
				data[0], data[1], data[2], data[3] = byte(l>>24), byte(l>>16), byte(l>>8), byte(l)
				m.WritePacket(av.Packet{Data: data, Time: ts, Idx: 0, Duration: 40 * time.Millisecond})
			}
		}
	}
}

func boolByte(b bool) byte {
	if b {
		return 1
	}
	return 0
}

// parameter sets from a real x265 stream (320x240)
func testH265ParamSets() (vps, sps, pps []byte) {
	vps = []byte{0x40, 0x01, 0x0c, 0x01, 0xff, 0xff, 0x04, 0x08, 0x00, 0x00, 0x03, 0x00, 0x9e, 0x08, 0x00, 0x00, 0x03, 0x00, 0x00, 0x3c, 0x95, 0x98, 0x09}
	sps = []byte{0x42, 0x01, 0x01, 0x04, 0x08, 0x00, 0x00, 0x03, 0x00, 0x9e, 0x08, 0x00, 0x00, 0x03, 0x00, 0x00, 0x3c, 0x90, 0x01, 0x41, 0x01, 0xe2, 0xcb, 0x2b, 0x34, 0x92, 0x65, 0x78, 0x0b, 0x70, 0x20, 0x20, 0x00, 0x40, 0x00, 0x00, 0x03, 0x00, 0x40, 0x00, 0x00, 0x03, 0x02, 0x82}
	pps = []byte{0x44, 0x01, 0xc1, 0x72, 0x86, 0x0c, 0x46, 0x24}
	return
}
