package alttp

import "testing"

const (
	ptRoomPotData    = uint32(0x16018)
	ptSpriteDropData = uint32(0x16268)
)

func (h *skScenario) potWord(i int, table uint32, room int) uint16 {
	e := h.gs[i].e
	o := table + uint32(room)*2
	return uint16(e.WRAM[o]) | uint16(e.WRAM[o+1])<<8
}

func (h *skScenario) setPotBits(i int, table uint32, room int, bits uint16) {
	e := h.gs[i].e
	o := table + uint32(room)*2
	v := h.potWord(i, table, room) | bits
	e.WRAM[o], e.WRAM[o+1] = uint8(v), uint8(v>>8)
}

func (h *skScenario) expectPotWord(when string, table uint32, room int, want uint16) {
	h.t.Helper()
	for i := range h.gs {
		if got := h.potWord(i, table, room); got != want {
			h.t.Errorf("%s: g%d: expected $%05x room $%03x = $%04x; got $%04x", when, i+1, table, room, want, got)
		}
	}
}

// ptSettleFrames covers a read of every chunk of the tables (40 frames) and a send (every 32 frames):
const ptSettleFrames = 120

func TestPotsScenario_CollectedPotsAndDropsMerge(t *testing.T) {
	h := newSKScenario(t, 3)
	for i := range h.gs {
		h.inDungeon(i, 0)
	}
	h.frames(ptSettleFrames)

	// g1 lifts two pots of the Eastern Palace's room $0099 and g2 another; g3 kills an enemy with a drop in the last
	// room of the tables:
	h.setPotBits(0, ptRoomPotData, 0x99, 0x8000|0x0400)
	h.setPotBits(1, ptRoomPotData, 0x99, 0x0001)
	h.setPotBits(2, ptSpriteDropData, 0x127, 0x0020)
	h.frames(ptSettleFrames)
	h.expectPotWord("after the pots", ptRoomPotData, 0x99, 0x8401)
	h.expectPotWord("after the drop", ptSpriteDropData, 0x127, 0x0020)
	h.expectPotWord("other rooms", ptRoomPotData, 0x98, 0)
	h.expectPotWord("other rooms", ptSpriteDropData, 0x99, 0)
}

func TestPotsScenario_NotInVanilla(t *testing.T) {
	h := newSKScenarioROM(t, 2, "ZELDANODENSETSU", nil)
	h.inDungeon(0, 0)
	h.inDungeon(1, 0)
	h.frames(ptSettleFrames)
	h.setPotBits(0, ptRoomPotData, 0x99, 0x0001)
	h.frames(ptSettleFrames)
	if got := h.potWord(1, ptRoomPotData, 0x99); got != 0 {
		t.Errorf("vanilla: expected $7F6018 untouched; got $%04x", got)
	}
}
