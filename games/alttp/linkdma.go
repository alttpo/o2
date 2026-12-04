package alttp

import (
	"encoding/hex"
	"strings"
)

// Link's graphics DMA source addresses ($0AC0..$0AD7)
//
// The main loop runs the module (which draws Link's OAM entries and sets his pose, $0100..$0109), then
// PrepareOAMForTransfer, which looks up the DMA source addresses of his chrs for the pose in its tables, and the NMI
// uploads those. The trampoline runs between the module and PrepareOAMForTransfer, so the sources in WRAM then are the
// previous frame's: drawing the copied entries with them showed the previous pose's sword and shield, a frame late. o2
// computes them from the copied pose instead, as PrepareOAMForTransfer will.

// the DMA source addresses, $0AC0..$0AD7:
const (
	linkDMASourceWRAM  = 0x0AC0
	linkDMASourceCount = (0x0AD8 - linkDMASourceWRAM) / 2
)

// linkDMACodeAddr is where PrepareOAMForTransfer computes the sources, in US and JP 1.0 and the randomizers built on
// them:
const linkDMACodeAddr = 0x00865C

// linkDMACode is its code there; ???? are the operands of its table lookups, in the order of linkDMATables' fields:
var linkDMACode = strings.Join([]string{
	"c231",                       // REP #$31
	"ae0001", "bd????", "8dcc0a", // LDX $0100; LDA head,X; STA $0ACC
	"690002", "8dce0a", // ADC #$0200; STA $0ACE
	"bd????", "8dd00a", "18690002", "8dd20a", // LDA body,X; STA $0AD0; CLC; ADC #$0200; STA $0AD2
	"ae0201", "bd????", "8dd40a", // LDX $0102; LDA aux,X; STA $0AD4
	"ae0401", "bd????", "8dd60a", // LDX $0104; LDA aux,X; STA $0AD6
	"e210",                                             // SEP #$10
	"ae0701", "bd????", "8dc00a", "18698001", "8dc20a", // LDX $0107; LDA sword,X; STA $0AC0; CLC; ADC #$0180; STA $0AC2
	"ae0801", "bd????", "8dc40a", "1869c000", "8dc60a", // LDX $0108; LDA shield,X; STA $0AC4; CLC; ADC #$00C0; STA $0AC6
	"ad0901", "29f800", "4a4aa8", // LDA $0109; AND #$00F8; LSR; LSR; TAY
	"ad0901", "0aaa", "bd????", "8dc80a", // LDA $0109; ASL; TAX; LDA item,X; STA $0AC8
	"18bb", "7d????", "8dca0a", // CLC; TYX; ADC item.offsets,X; STA $0ACA
}, "")

// linkDMATables are the addresses (bank $00) of PrepareOAMForTransfer's tables:
type linkDMATables struct {
	head, body, aux1, aux2, sword, shield, item, itemOffsets uint16
}

// findLinkDMATables reads the tables' addresses from PrepareOAMForTransfer's code.
func (g *Game) findLinkDMATables() (t linkDMATables, ok bool) {
	ops := []*uint16{&t.head, &t.body, &t.aux1, &t.aux2, &t.sword, &t.shield, &t.item, &t.itemOffsets}
	n := 0
	for i := 0; i < len(linkDMACode); i += 2 {
		addr := uint32(linkDMACodeAddr + i/2)
		if linkDMACode[i:i+2] == "??" {
			if linkDMACode[i+2:i+4] != "??" {
				panic("linkDMACode: operand is not a word")
			}
			v, ok := g.romU16(addr)
			if !ok {
				return t, false
			}
			*ops[n] = v
			n++
			i += 2
			continue
		}
		want, err := hex.DecodeString(linkDMACode[i : i+2])
		if err != nil {
			panic(err)
		}
		if b, ok := g.romU8(addr); !ok || b != want[0] {
			return t, false
		}
	}
	if n != len(ops) {
		panic("linkDMACode: wrong number of operands")
	}
	return t, true
}

// linkDMASources returns the DMA source addresses $0AC0..$0AD7 (by (address - $0AC0) / 2) that
// PrepareOAMForTransfer computes from the pose ($0100..$0109). ok is false if a table entry is not in ROM.
func (g *Game) linkDMASources(t *linkDMATables, pose []byte) (src [linkDMASourceCount]uint16, ok bool) {
	u16 := func(a uint16) uint16 {
		o := a - linkOAMCopyPoseWRAM
		return uint16(pose[o]) | uint16(pose[o+1])<<8
	}
	ok = true
	read := func(table uint16, x uint16) uint16 {
		v, k := g.romU16(uint32(table) + uint32(x))
		ok = ok && k
		return v
	}
	set := func(wram uint16, v uint16) { src[(wram-linkDMASourceWRAM)/2] = v }

	x := u16(0x0100)
	set(0x0ACC, read(t.head, x))
	set(0x0ACE, read(t.head, x)+0x0200)
	set(0x0AD0, read(t.body, x))
	set(0x0AD2, read(t.body, x)+0x0200)
	set(0x0AD4, read(t.aux1, u16(0x0102)))
	set(0x0AD6, read(t.aux2, u16(0x0104)))
	// 8-bit X from here:
	set(0x0AC0, read(t.sword, uint16(pose[0x0107-linkOAMCopyPoseWRAM])))
	set(0x0AC2, src[0]+0x0180)
	set(0x0AC4, read(t.shield, uint16(pose[0x0108-linkOAMCopyPoseWRAM])))
	set(0x0AC6, src[2]+0x00C0)
	// LDA $0109 reads $010A too; neither Y nor the 8-bit X keep its bits:
	v := uint16(pose[0x0109-linkOAMCopyPoseWRAM])
	item := read(t.item, (v<<1)&0xFF)
	set(0x0AC8, item)
	set(0x0ACA, item+read(t.itemOffsets, (v&0xF8)>>2))
	return
}
