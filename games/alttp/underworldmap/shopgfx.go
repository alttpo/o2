package underworldmap

// Shops' item graphics (z3randomizer's shopkeeper.asm, in every randomizer built on it: VT, DR, OR)
//
// A randomizer's shop draws its items with chrs of its own: as the shopkeeper spawns (SpritePrep_ShopKeeper), it finds
// the shop in ShopTable by the room ($A0), records the shop in ShopId and ShopType ($7F5050-$7F5051; ShopType $FF
// when the room has none, a vanilla shop), and for each item queues its graphics for the NMI (SetupTileTransfer): the
// item's StandingItemGraphicsOffsets value on ItemGFXStack ($7ECB00) and the VRAM word address !FREE_TILE + 32 words
// per item ($5C60: OBJ chrs $1C6, $1C8, $1CA), or !FREE_TILE_ALT with ShopType's bit 4 ($5A40), on ItemTargetStack
// ($7ECB40), pushed at ItemStackPtr ($0226), which the NMI's TransferItemGFX empties (TransferItemToVRAM: 2x2 chrs, the
// bottom row $100 words on, as the standing items' slots). The stacks keep their entries after the NMI took them: until
// something else queues graphics, the entries the shop queued last are still there.
//
// ShopTable's rows are 8 bytes: the shop's id, its room (16-bit), the overworld door (16-bit), its type, merchant and
// SRAM index; a row whose id is $FF ends it.

// The WRAM the shops use, which FindShopGfxTables checks the ROM's code uses:
const (
	// ShopIDWRAM is ShopId, ShopType after it:
	ShopIDWRAM = 0x7F5050
	// ItemGFXStackWRAM and ItemTargetStackWRAM are the stacks of graphics queued for the NMI, ItemStackMax words each:
	ItemGFXStackWRAM    = 0x7ECB00
	ItemTargetStackWRAM = 0x7ECB40
	ItemStackMax        = 0x20
	// ShopItemsMax is how many items a shop has at most:
	ShopItemsMax = 3
)

// ShopGfxTables are where a ROM keeps its shops' item graphics (FindShopGfxTables).
type ShopGfxTables struct {
	// Table is ShopTable; FreeTile and FreeTileAlt are !FREE_TILE and !FREE_TILE_ALT:
	Table                 uint32
	FreeTile, FreeTileAlt uint16
	// Offsets is StandingItemGraphicsOffsets, ROMBase ItemReceiptGraphicsROM and Decompress DecompressAllItemGraphics,
	// as in DropGfxTables:
	Offsets, ROMBase, Decompress uint32
}

// shopTableSig is the start of SpritePrep_ShopKeeper: `PHX : PHY : PHP : REP #$30 : LDX.w #$0000 : LDA.l
// ShopTable+1,X : CMP.b RoomIndex`:
var shopTableSig = []int{0xDA, 0x5A, 0x08, 0xC2, 0x30, 0xA2, 0x00, 0x00, 0xBF, -1, -1, -1, 0xC5, 0xA0}

// tileTransferSig is SetupTileTransfer: `LDA.l ShopType : BIT.w #$0010 : BNE .alt_vram : TXA : LSR #2 : CLC : ADC.w
// #!FREE_TILE : BRA .store_target : .alt_vram TXA : LSR #2 : CLC : ADC.w #!FREE_TILE_ALT : .store_target LDX.w
// ItemStackPtr : STA.l ItemTargetStack,X : TYA : ASL : TAX : LDA.l StandingItemGraphicsOffsets,X : LDX.w ItemStackPtr
// : STA.l ItemGFXStack,X`:
var tileTransferSig = []int{
	0xAF, 0x51, 0x50, 0x7F, 0x89, 0x10, 0x00, 0xD0, 0x09, 0x8A, 0x4A, 0x4A, 0x18, 0x69, -1, -1, 0x80, 0x07,
	0x8A, 0x4A, 0x4A, 0x18, 0x69, -1, -1, 0xAE, 0x26, 0x02, 0x9F, 0x40, 0xCB, 0x7E,
	0x98, 0x0A, 0xAA, 0xBF, -1, -1, -1, 0xAE, 0x26, 0x02, 0x9F, 0x00, 0xCB, 0x7E,
}

// FindShopGfxTables finds a ROM's shops' item graphics; false for a ROM without them (vanilla, whose shops draw their
// items from the room's sprite sheets).
func FindShopGfxTables(rom []byte) (t ShopGfxTables, ok bool) {
	table := findSig(rom, shopTableSig)
	transfer := findSig(rom, tileTransferSig)
	receipt := findSig(rom, receiptROMSig)
	decomp := findSig(rom, decompressAllSig)
	if len(table) != 1 || len(transfer) != 1 || len(receipt) != 1 || len(decomp) != 1 {
		return t, false
	}
	t.Table = long(rom[table[0]+9:]) - 1
	x := rom[transfer[0]:]
	t.FreeTile = uint16(x[14]) | uint16(x[15])<<8
	t.FreeTileAlt = uint16(x[23]) | uint16(x[24])<<8
	t.Offsets = long(x[36:])
	r := rom[receipt[0]:]
	t.ROMBase = uint32(r[4])<<16 | uint32(r[1]) | uint32(r[2])<<8
	t.Decompress = busOf(decomp[0])
	return t, true
}

// InShop reports whether the shop ShopId names is in room: whether the items SpritePrep_ShopKeeper queued last are
// those of the shop the player is in.
func (t *ShopGfxTables) InShop(rom []byte, id uint8, room uint16) bool {
	o := int(romOffset(t.Table))
	for i := 0; i < 0x100 && o+8 <= len(rom); i, o = i+1, o+8 {
		r := rom[o : o+8]
		if r[0] == 0xFF {
			break
		}
		if r[0] == id && uint16(r[1])|uint16(r[2])<<8 == room {
			return true
		}
	}
	return false
}

// ShopUploads returns what the shop of type shopType (ShopType) queued for its items: the source (ItemGFXStack) and
// target (ItemTargetStack) of each item it has, the latest it queued (the lowest entry of the stacks) for each item's
// target, 0 for an item without. sources and targets are the stacks' entries.
func (t *ShopGfxTables) ShopUploads(shopType uint8, sources, targets []uint16) (src, target [ShopItemsMax]uint16) {
	base := t.FreeTile
	if shopType&0x10 != 0 {
		base = t.FreeTileAlt
	}
	n := min(int(shopType&0x03), ShopItemsMax)
	for k := 0; k < n; k++ {
		want := base + uint16(k)*0x20
		for i := 0; i < len(targets) && i < len(sources); i++ {
			if targets[i] == want && sources[i] != 0 {
				src[k], target[k] = sources[i], want
				break
			}
		}
	}
	return
}
