package h265parser

import (
	"fmt"
	"strings"
)

// PTL holds the general profile/tier/level fields of an H.265 SPS.
type PTL struct {
	SpaceTierProfile byte // profile_space(2) | tier_flag(1) | profile_idc(5)
	Compat           [4]byte
	Constraint       [6]byte
	Level            byte
}

// spsPTL extracts profile_tier_level from an SPS NAL (including 2 byte NAL header).
// The fixed layout is: NAL hdr(2) | vps_id(4) max_sub_layers_minus1(3) temporal_nesting(1) | PTL(12 bytes).
func spsPTL(sps []byte) (PTL, error) {
	var p PTL
	rbsp := make([]byte, 0, 20)
	zeros := 0
	for i := 2; i < len(sps) && len(rbsp) < 15; i++ {
		if zeros >= 2 && sps[i] == 3 { // emulation prevention byte
			zeros = 0
			continue
		}
		if sps[i] == 0 {
			zeros++
		} else {
			zeros = 0
		}
		rbsp = append(rbsp, sps[i])
	}
	if len(rbsp) < 13 {
		return p, fmt.Errorf("h265parser: SPS too short for profile_tier_level")
	}
	p.SpaceTierProfile = rbsp[1]
	copy(p.Compat[:], rbsp[2:6])
	copy(p.Constraint[:], rbsp[6:12])
	p.Level = rbsp[12]
	return p, nil
}

// CodecString returns the RFC 6381 / ISO 14496-15 codec string, e.g. hvc1.1.6.L93.B0.
func (p PTL) CodecString(fourcc string) string {
	space := ""
	if s := p.SpaceTierProfile >> 6; s > 0 {
		space = string('A' + rune(s-1))
	}
	tier := "L"
	if p.SpaceTierProfile&0x20 != 0 {
		tier = "H"
	}
	// compatibility flags are written bit-reversed, as hex without leading zeros
	var rev uint32
	c := uint32(p.Compat[0])<<24 | uint32(p.Compat[1])<<16 | uint32(p.Compat[2])<<8 | uint32(p.Compat[3])
	for i := 0; i < 32; i++ {
		rev = rev<<1 | (c>>uint(i))&1
	}
	parts := []string{
		fmt.Sprintf("%s%d", space, p.SpaceTierProfile&0x1f),
		fmt.Sprintf("%X", rev),
		fmt.Sprintf("%s%d", tier, p.Level),
	}
	last := 5
	for last >= 0 && p.Constraint[last] == 0 {
		last--
	}
	for i := 0; i <= last; i++ {
		parts = append(parts, fmt.Sprintf("%X", p.Constraint[i]))
	}
	return fourcc + "." + strings.Join(parts, ".")
}
