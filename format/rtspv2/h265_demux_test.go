package rtspv2

import "testing"

func TestH265DemuxSingleNALAndAggregation(t *testing.T) {
	c := &RTSPClient{videoCodec: 0}
	idr := append([]byte{19 << 1, 1}, make([]byte, 20)...)
	trailN := append([]byte{0, 1}, make([]byte, 20)...)

	pk := c.handleH265Payload(idr, nil)
	if len(pk) != 1 || !pk[0].IsKeyFrame {
		t.Fatalf("single IDR NAL: %+v", pk)
	}
	if pk = c.handleH265Payload(trailN, nil); len(pk) != 1 || pk[0].IsKeyFrame {
		t.Fatalf("TRAIL_N NAL: %+v", pk)
	}
	// aggregation packet carrying two NALs
	ap := []byte{48 << 1, 1}
	for _, n := range [][]byte{trailN, idr} {
		ap = append(ap, byte(len(n)>>8), byte(len(n)))
		ap = append(ap, n...)
	}
	if pk = c.handleH265Payload(ap, nil); len(pk) != 2 || pk[0].IsKeyFrame || !pk[1].IsKeyFrame {
		t.Fatalf("AP: %+v", pk)
	}
}
