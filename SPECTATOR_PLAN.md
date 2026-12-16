# Plan: spectator mode

An o2 client joins a group as a **spectator**: it is not a player, other clients never see it, and it never sends
sync data. Its web UI shows a **Spectate** page with one or more views. Each view draws the game as a chosen player
sees it: the room or area they are in, with the changes they made to it, and the players in it drawn the way the game
draws them. Each view has its own player picker, so one spectator can watch several players at once. Enemies,
bosses, the HUD and other game sprites are left out.

Two server protocol additions go with it, for players as well as spectators: a client can be **in several sectors
at once**, and can **broadcast one message to several sectors** in one packet.

## What exists today

- **p5 server** (`../o2-server/p5server.go`): every join takes a slot in `p5Group.Slots`. The slot's index is the
  player index, and the server broadcasts `player-info` and `fact-list` for the slot to everyone. Relays go to every
  live slot, and sector relays only to slots whose `Sector` matches. Nothing marks a slot as one that only listens.
- **o2 game without an SNES**: `ViewModel.ROMSelected` creates the game as soon as a ROM is loaded, and the game's
  `run` loop reads `g.client.Read()` with or without a device. A ROM is enough to receive and decode a group's traffic.
- **o2 outbound paths**: `sendRaw` sends join, sector, echo, who-is and fact-get/fact-put packets; `send` /
  `frameBatch` / `sendBroadcast` send broadcast-all and broadcast-sector. `sendPackets` only runs on SNES reads, but
  some things send without an SNES frame: `tickNet` and `tickFacts` (fact uploads of the facts built from the ROM),
  run timing (`sendRunTimingBeat`, and the observer's `MsgRunRestore` in `runrestore.go`), and group reset
  (`reset.go`).
- **What o2 keeps per remote player** (`Player`): module, location, `X/Y`, `XOffs/YOffs` (`$E2-$011A`, `$E8-$011C`:
  the sender's BG2 scroll without shake), dungeon and entrance, an SRAM shadow (`MsgSRAM`: room flags
  `$000-$250`, area flags `$280-$340`, items), `Sprites` (the OAM list in front-to-back order, with chrs `$00-$1F`
  bound to fact tiles), `Map16` (the area's change log; sent to everyone), and `Manip` (the room's manipulable
  objects, state based; sent to everyone). Sprites and room state are sector messages. `DeserializeSpritePalettes`
  throws the palettes away, and `DeserializeSpriteChrs` keeps chrs below `$20` only, so follower chrs (fact `0x01`)
  are dropped.
- **Map drawing** (`games/alttp/underworldmap`): an emulated SNES runs the game's own loaders.
  - Underworld: `readRoomGfx` reads BG1/BG2 tilemaps (WRAM `$2000`/`$4000`, 64×64), VRAM chr, CGRAM (`$7EC300`) and
    the BG2 effect (`$0414`). `roomGfx.render` already draws BG1 and BG2 separately by priority, but it flattens
    them into one opaque 512×512 image right away.
  - Overworld: `areaGfx.render` expands the area's map16 array (`$7E2000`) through `Map16Definitions` and draws **BG2
    only**, both priorities in one flattened image. Overlays (BG1/subscreen: the Lost Woods canopy, fog, rain, the
    pyramid) aren't drawn.
  - Both are generated in bulk by the shared streams (`Shared`, `SharedOverworld`); nothing loads one room or area on
    demand from a given game state.
- **Sprite graphics**: `linkfact.go` builds fact `0x00` (LinkGraphics plus swords, shields and items), and
  `followerfact.go` builds fact `0x01`. `remoteLinkFact` gets a remote player's fact data: the local copy if the hash
  matches, otherwise a download. `linkfact.go:spriteSheet` decompresses any sprite sheet from the ROM.

## Design overview

```
 o2-server ── spectator entry (hidden, receive-only; relays & fact-puts from it dropped)
     │ relay-all, relay-sector (spectator is in the sectors of every spectated player: set-sectors),
     │ player-info, fact-list/data
     ▼
 o2 Game (spectator mode: no SNES, outbound allow-list)
     │ Player state: location, XOffs/YOffs, SRAM shadow, Sprites (+palettes, +follower chrs), Map16, Manip
     ▼
 spectate.Views: view 1..8, each {player, camera mode}
     │
 spectate.Scene loader ── underworldmap.Loader (own emulator, shared by all views): room/area tilemaps, chr,
     │   CGRAM, effect, base manip (memoized by room/area + entrance + the player's SRAM flags)
     ▼
 spectate.Frame, per view on its own goroutines: 256×224 viewport, per-frame from tilemaps
     base tilemap ⊕ overlay (map16 / manip) → BG1.lo BG1.hi BG2.lo BG2.hi
     player OAM lists → S0 S1 S2 S3
     Mode 1 priority compositing + the room's color math
     ▼
 /ws/spectate/{view} (one socket per view, 60 fps RGBA) ──► SpectatePage: grid of views, each a worker-drawn
     canvas + picker + camera
```

## 1. Server: spectator joins (o2-server)

The guarantee that a spectator can't corrupt the game should not depend only on the client, so the server enforces it.

1. **Join flag.** `P5Join` gets a trailing `flags u8` after `auth`, with bit 0 = spectator. The encoder always writes
   `auth` (a zero-length tiny when there's no password) when flags are non-zero. `p5DecodeJoin` reads flags if bytes
   remain after auth. `authorize` already treats a zero-length `Auth` as none (`p5auth.go:70`), so this works with
   groups that have no password.
2. **Separate spectator table.** `p5Group.Spectators map[ClientKey]*p5Spectator` (addr, session, sector state,
   `LastSeen`). Spectators don't take a slot or a player index, aren't counted against `maxSlots` (they get their
   own cap, e.g. 16 per group), and never appear in `player-info`, `player-left` or `fact-list` for others.
   `p5Ref` gets `spectator bool`.
3. **Receive-only.** From a spectator the server accepts join, leave, join-sector/leave-sector/set-sectors (1b),
   echo, who-is and fact-get. It drops broadcast-all, broadcast-sector, broadcast-sectors (1c) and fact-put. For fact-put it answers `fact-status rejected`,
   so a client bug shows up in the log; the others it drops silently. Each dropped packet is counted in metrics.
4. **Receiving.** `relay` and `broadcast` also send to spectators. Sector relays go to a spectator whose sector
   matches, exactly as for players. On join the spectator gets `sendRoster` (every live player and their fact lists).
5. **No group creation, no password setting.** A spectator join to a group that doesn't exist gets a new
   `join-nak` reason `P5NakNoGroup` (o2 shows "group has no players yet" and retries every few seconds). A spectator
   can't set the group's password token, but has to present it.
6. **Ack flags.** `join-ack` gets a trailing `flags u8`. Bit 0 is set when the join was accepted as a spectator, and
   the index is then `0xFFFF`. Bit 1 says the server supports set-sectors and broadcast-sectors (1b, 1c). An old
   server sends the 11-byte ack without flags and would have made the spectator a visible player, so o2 leaves at
   once and shows "this server doesn't support spectators". A player that gets no flags just keeps using join-sector
   and one broadcast-sector per sector, as now.
7. **Lifetime.** Spectators expire on the same timeout as players. A group whose last player leaves is dropped even
   if spectators remain (spectators get `player-left` for everyone, then `join-nak not-joined` on their next echo).
8. Tests in `protocol05_test.go`: hidden from roster and player-info; relays and fact-puts dropped; receives relay-all
   and the relay-sector of each sector it's in; nak on a missing group; password required; ack flags; the cap of 16
   spectators; expiry; the group is dropped with only spectators left.

### 1b. Several sectors per client (players and spectators)

- New client → server kind **`set-sectors` (`0x0B`)**: `seq u8, n u8, n × sector u32`. It replaces the client's
  whole sector set; `n = 0` leaves every sector. At most `p5MaxSectors = 8` (more → the packet is ignored, not
  acked); duplicates are collapsed. It's acked with the existing `sector-ack(seq)`.
- join-sector and leave-sector stay, as set-sectors of `{sector}` and `{}`, in the same `seq` space. alttpo keeps
  sending them unchanged.
- `p5Slot` (and the spectator entry) replace `InSector`/`Sector` with `Sectors [p5MaxSectors]uint32` and `NSectors
  uint8`. Migration keeps the set as it keeps the sector today.
- `relay` for a sector send goes to a client if its set contains the target (1c generalizes this).
- The dispatch check `kind > P5BroadcastSector` (unknown kinds) moves up to the new highest client kind.

### 1c. One broadcast to several sectors

- New client → server kind **`broadcast-sectors` (`0x0C`)**: `n u8 (1..8), n × sector u32, data`. The server sends
  `data` once to every live client (players and spectators, never the sender) whose set contains **any** of the
  listed sectors.
- What each recipient gets is the ordinary **`relay-sector` (`0x8B`)**, with `Sector` set to the first listed
  sector that the recipient is in. Receivers drop a relay-sector whose sector isn't one they're in: alttpo
  (`receive.as:305`) and o2 (`net.go:545`) both do that today. Choosing a sector the recipient is in means both
  accept these relays without any change, and no new server → client kind is needed.
- A client in two of the listed sectors gets one copy.
- Tests: fan-out with overlapping sets, one copy per recipient, the sector chosen per recipient, sender excluded, the
  limit of 8, spectators can't send it, and set-sectors/join-sector/leave-sector sharing one `seq`.

alttpo needs no change, since it never sees spectators, receives these relays in the format it already reads, and
can keep joining one sector. It can use set-sectors and broadcast-sectors later if it wants to.

## 2. o2: spectator mode and the send gate

1. **Setting.** The server view (`engine/serverviewmodel.go`, `serverview.tsx`) gets a "Join as spectator" checkbox,
   saved in the config. `games.Client` exposes `Spectator() bool`. Changing it while connected leaves and rejoins
   (new `joinSeq`).
2. **`client/protocol05`**: `Join.Flags`, `MakeJoin` writes auth + flags, the `Message` decode of `JoinAck` reads the
   optional flags byte (`Spectator`, `MultiSector`), a `NakNoGroup` constant, `MakeSetSectors(seq, []uint32)` and
   `MakeBroadcastSectors([]uint32, data)`. `Hub` (the test server) implements sections 1, 1b and 1c so the o2 tests
   run against the same rules.
3. **One gate in front of every outbound packet.** In spectator mode, `sendRaw` passes only an allow-list of kinds
   (join, leave, sector, echo, who-is, fact-get; "sector" covers join-sector, leave-sector and set-sectors), and
   `send`, `sendBroadcast` and `flushBatch` return before writing.
   Anything refused is counted per kind and logged once (bandwidth page: "spectator: refused N"). A gate at the
   socket is better than finding every caller: run-restore, reset, sfx and run timing are all covered without
   touching them. Callers that do work before sending are skipped outright for clarity:
   - `buildLocalFacts`/`tickFacts`: no fact uploads (`fact-put` isn't on the list anyway).
   - `sendPackets`, `sendRunTimingBeat`, run-restore and the reset state machine: return at the top when spectating.
   - `MsgReset` received: a spectator doesn't take part in a group reset. It just forgets the per-location state it
     keeps.
4. **No SNES.** In spectator mode `ProvideQueue` stores nil. The device picker shows "not used while spectating", so
   o2 never reads or writes the SNES. No ROM patch is needed either; the unpatched ROM is what the renderer loads.
5. **Index.** The ack index `0xFFFF` is never assigned to `g.local` (`assignLocalIndex` skips it). Every remote
   player is in `players[]` by its server index as today. `g.local` stays out of the players list, and its module
   stays 0, so the "is the local player here" checks (`DeserializeManip`'s `here`, map16 `live`) stay false.
6. **A set of sectors.** `localSector() (uint32, bool)` becomes `localSectors() []uint32`, sorted and deduplicated.
   For a player it is `{broadcastSector(local.Location)}`, or empty where it returns "none" today. For a spectator
   it is the union of `broadcastSector(p.Location)` over every view's player that is in game (2b). `netState` keeps
   the set it last sent instead of `inSector`/`sector`. `tickSector` sends set-sectors when the set changes and
   resends it until acked, with the same `seq` handling as now. Against a server without the multi-sector flag it
   sends join-sector or leave-sector, and a set of more than one is cut to its first sector. The spectator's views
   of the other players then show "this server can't show more than one location at a time".
7. **Receive filter.** The relay-sector check in `handleNetMessage` (`net.go:545`) accepts the relay if `m.Sector` is
   in `localSectors()`, instead of comparing it with the one sector.
8. **Test: a spectator sends nothing but control packets.** Add a test that runs three `createTestGameSync` players
   in different rooms and areas and a spectator `Game` with a view on each of them, through the `Hub`. It plays back
   a recorded session (o2's `$TMPDIR/o2-*.log` traffic or the existing compat test packets) covering every message
   type, including reset and run restore, while the players move between locations so the spectator's sector set
   changes. It asserts three things: every packet that left the spectator is on the allow-list; the spectator got
   each player's sector messages exactly once; and the players' state is byte-identical to a run without the
   spectator.

### 2a. o2 sending to several sectors

`gameSectorMessage` gets a target set instead of one location. `makeSectorMessageTo(locations ...uint32)` builds it
and `sendBroadcast` sends one broadcast-sectors when the server supports it and the set has more than one sector, and
one broadcast-sector per sector otherwise. `frameBatch` batches sector messages by their target set rather than
assuming the local sector.

`sendEnemiesKilledRecent` sends one packet per recent room, in rotation. Its messages differ per room, so they can't
share one broadcast, and it stays as it is.

### 2b. Several views

- `spectate.Views` in the game: up to 8 views (`p5MaxSectors`), each `{id, player name, player index, camera mode,
  session}`. Views are keyed by player name and bound to the index from player-info, so a player that reconnects
  under a new index is picked up again. Two views may show the same player, for example with different camera
  modes.
- The sector set (2.6) is the union of the views' players' sectors, so two views of players in the same room
  share one sector and one copy of each relay.
- Everything per player (palettes, facts, map16, manip, SRAM shadow) is already kept for every player, so views
  need nothing extra on the receive side. Facts are fetched for every player in any viewed location.
- The loader and scene memo (5) are shared by all views: two views in the same room with the same flags use one
  scene. The memo grows to about 64 scenes.
- **Player snapshots.** Views render on their own goroutines (10), but `Player` is written by the game loop under
  `stateLock`. So after each message that changes what a view draws, the game loop publishes an immutable
  `spectate.PlayerSnapshot` per player through an `atomic.Pointer`: location, module, X/Y, scroll offsets, the sprite
  list with its offsets and palettes, fact data references, the map16 entries, manip slots and the SRAM flags the
  loader needs. Renderers only ever read snapshots, never `Player`, so they don't contend with the game loop or with
  each other. A snapshot is a few KB, copied at most 60 times a second per player.

### 2c. Players seen through room and area transitions (o2 and alttpo)

What happens today, in both clients the same way:
- **Sender**: during a scroll transition (module $09 sub ≥ 1, module $07 sub $02 or $19; `isInScreenTransition` /
  `is_in_screen_transition`) the location it reports (`location`) stays on the room or area being left until the
  transition ends. Its sector (`actual_location`: `broadcast_sector()` in alttpo, the location o2 reads from WRAM)
  is already the new one, so its sprites and other sector messages only reach players in the new room.
- **Receivers**: they skip a player in transition altogether (o2 `remotesprites.go:1136`, alttpo
  `pre_frame.as:378-381`). They also skip anyone whose reported location isn't theirs, which a transitioning
  player's isn't for the players in the new room.

So during every transition the player disappears for everyone: from the old room because receivers skip them, and
from the new room because their reported location doesn't match yet.

The change, the same in both clients:
1. **Send to both.** While in transition and the reported location's sector differs from the actual one, the
   **sprite packet** (sprite chrs, sprites, palettes, and the sector extras that share its packet) goes to both
   sectors with one broadcast-sectors. Without the server's multi-sector flag the client sends two
   broadcast-sector packets instead, only for the length of the transition (about half a second). Everything else
   (room state, enemies killed, manip) keeps going to the actual sector only, because it describes the new room.
   - o2: `addLinkSprites` goes into a `makeSectorMessageTo(location, actual)` message during transitions (2a).
   - alttpo: `send_sprites` and `send_sector_extra` call a new `make_packet_broadcast_to_sectors(array<uint32>)`
     instead of `make_packet_broadcast_to_sector(broadcast_sector())`. The join-ack handler reads the optional flags
     byte (`receive.as:234`): it only requires 11 bytes today, so the extra byte is already tolerated. Protocol.as
     gets `p5_broadcast_sectors = 0x0C`.
2. **Draw through transitions.** Receivers replace "skip while in transition" with: a player in transition is drawn
   if their sprites are fresh (younger than `remote_sprites_stale` in alttpo, the 250 ms rule in o2) and the relay
   that brought them was for a sector the receiver is in. The relay-sector filter already guarantees the second
   part, so the check is freshness alone. The location-equality check is skipped while the sender is in transition.
   Positions need no change: OAM plus the sender's scroll offsets is in absolute coordinates in both the underworld
   and the overworld, so for players in the old room Link walks off the edge of their screen, and for those in the
   new room he walks in.
3. **Mixed versions.** A receiver without step 2 still skips the transitioning player, as today. A sender without
   step 1 just isn't drawn by the players in the old room during its transitions, as today. There's nothing to
   negotiate between clients.
4. **Spectators** get this for free: a view follows its player's reported location, which is the old room during
   the transition, and the sprites now arrive there.
5. **Tests**: o2's `alttpo_compat_test.go` gains a transition case: a sender scrolling between two rooms, a receiver
   in each, both receivers draw it on every frame of the transition, and against a server without multi-sector the
   sender sends two packets. alttpo is compile-checked headlessly and tried with two emulators across a room scroll
   and an area scroll.

## 3. o2: what a spectator keeps about each player

- `DeserializeSpritePalettes`: keep the palettes instead of discarding them: `Sprites.palettes [8][16]uint16`,
  `Sprites.palMask uint8`. This is the sender's own sprite CGRAM (tunic colour included). It's cheap, so do it in
  every mode.
- `DeserializeSpriteChrs`: bind chrs up to `$3F` (fact `0x01`, followers). In player mode `remoteChrTile` keeps
  ignoring them as it does now.
- Fact downloads: the spectator calls `remoteLinkFact`, and a new `remoteFollowerFact`, for the spectated player and
  the others in the same location. `fact-get` is allowed. When the hash matches the fact built locally from the ROM,
  no download happens.
- Nothing else is new: location, scroll offsets, SRAM shadow, `Map16` and `Manip` are already kept. Map16 is logged
  per sender while the spectator isn't "in" the area, so `live` stays false, which doesn't matter for drawing.

## 4. Layered rendering (underworldmap)

Today's renderers flatten priorities and layers into one opaque image. The spectator needs the layers kept apart,
with transparency, so sprites can go between them and overlays can change single tiles.

1. **`Scene`**, the drawable state of one loaded room or area, built once and never mutated:
   ```go
   type Scene struct {
       W, H      int            // tilemap size in 8×8 tiles: 64×64 (room, small area), 128×128 (large area)
       BG        [2][]uint16    // BG1, BG2 tilemaps (vhopppcc cccccccc); BG1 nil where the area has no overlay
       Chr       []byte         // BG 4bpp chr from VRAM $4000 (word $2000)
       CGRAM     [0x100]uint16
       Effect    uint8          // underworld $0414; overworld: the overlay's color math, see 6c
       Origin    image.Point    // world coordinates of tile (0,0): room (col*512, row*512) / AreaOrigin
       Bounds    CameraBounds   // see 7
       Manip     []ManipBase    // underworld: the room's slots after load ($0500/$0520/$0540/$0560..$05C0)
       Map16     []uint16       // overworld: the area's map16 array, and Defs to expand it
       Defs      []uint16
   }
   ```
   For the overworld, `BG[1]` (BG2) is expanded from `Map16` through `Defs` once, the way `areaGfx.render` does today.
2. **One tile drawer, four planes.** Merge `layer.drawBG` and `drawTiles` into
   `drawTile(plane *Plane, x, y int, word uint16, chr []byte)`, where a `Plane` is palette indices with 0 meaning
   transparent. A frame has `BG1lo, BG1hi, BG2lo, BG2hi`.
3. **The existing map images become a composition** of the four planes (same order and effects as
   `roomGfx.render` today). Regression test: hash every room PNG and area PNG before the refactor, and they must stay
   byte-identical after it, except the overworld when its overlay layer is added (6c), which gets new golden hashes
   checked by eye.

## 5. Loading a room or area on demand from a player's state

`underworldmap.Loader`: its own `emu` (not the shared streams', so spectating never waits for the map generation
and the reverse), with its own mutex.

- **Room**: `LoadRoom(entrance uint8, room uint16, roomFlags []byte) (*Scene, error)`. It restores the snapshot, runs
  `loadEntrance(entrance)` for the dungeon's blockset, palette and push-block table, writes the player's room flags
  (`$7EF000-$7EF24F` from their SRAM shadow) so opened doors, chests and bombed walls load opened, then runs
  `loadRoom(room)` and `readRoomGfx` plus the manip slots. The player's entrance is `p.DungeonEntrance`, which is
  already in the location message. If there's no entrance (never seen, or a randomizer entrance the peek can't
  resolve), fall back to the room's entrance from the shared stream (`Room.Entrance`).
- **Area**: `LoadArea(area uint8, owFlags []byte, progress ...) (*Scene, error)`. It writes the player's area flags
  (`$7EF280-$7EF33F`) and the world, then `loadArea` and the area's map16 array. The progress bytes that change areas
  (`$7EF3C5` and friends) come from the SRAM shadow when present.
- **Memo**: an LRU of about 64 scenes, shared by all views (2b), keyed by (room or area, entrance, hash of the flags used). A player walking
  back and forth costs nothing, and a flag change (a chest opened elsewhere) reloads the room once.
- Loads run on a worker goroutine. The view keeps showing the last frame with a "loading…" badge for the few ms it
  takes, so the frame loop never blocks on the emulator.

## 6. Overlays: map16 and manipulable objects

An overlay is a sparse `map[int]uint16` from tile index to tilemap word, per BG. When a tile is drawn, the overlay
word is used if there is one, else the scene's word. The scene is never written to, so each frame is
`f(scene, overlay, sprites, camera)`, and changing the overlay costs nothing.

### 6a. Overworld map16

- **Source**: the spectated player's `Map16` log when `rm.loc` matches their area, applied in log order. Before it,
  apply every other player's log for the same area in index order. The spectated player's game applied those too
  (Overworld Local sync), and their own log is applied last so it wins. Entries are already fixed up for bombed
  openings on receive (`fixMap16Entry`).
- **Expanding** an entry: `Pos/2` is the index into the area's map16 array (64 wide). `Tile` is a map16 number, and
  its 4 map8 words come from `Defs[Tile*4..]` and go into the BG2 overlay at (2·col, 2·row) … (2·col+1, 2·row+1).
- **Check against the game**: a test runs the game's own map16 drawing routine (the one `emitMap16Update` calls,
  `fnDraw`) in the loader's emulator for a sample of entries, reads the resulting tilemap and compares it with the
  overlay expansion.

### 6b. Underworld manipulable objects

From the spectated player's `Manip` when `Manip.room == p.DungeonRoom`. Each remote slot is matched to a base slot
by `ObjX` (and `Pos`, except push blocks), as `manipLocal.findLocal` does.
- **Revealed** (`Flags&1`): the 4 tiles (`Tiles` from the message, else the base slot's) go at `Pos`, `Pos+2`,
  `Pos+$80` and `Pos+$82` on the layer selected by `Pos&$2000`. The tile order is top left, bottom left, top right,
  bottom right, as in `$0560/$0580/$05A0/$05C0`.
- **Moved push block** (resting state, `Pos != base Pos`): draw the base slot's replacement tiles at the original
  position. Draw the block's original 4 tilemap words, read from the scene at the base position, at the new one.
  A block that fell into a pit just gets the replacement tiles.
- **Moving block** (states 1–4): draw it at the last resting position. The game draws the moving block with sprites
  that we don't receive, and the next state message fixes it.
- **Check against the game**: as for map16, a test runs `RoomDraw_16x16Single` (and the push-block steps
  `emitManipUpdate` uses) in the loader's emulator and compares tilemaps.

### 6c. Overworld BG1 overlays (step 4 follow-up)

Areas with an overlay (canopy, fog, rain, pyramid, the bridges) draw it on BG1 or the subscreen. To do: find where
the loader's emulator leaves the overlay tilemap after `loadArea` (the overlay load is one of the uploads the
emulator patches or skips), then fill `Scene.BG[0]` and its color math. Without this the overworld is still correct
apart from those areas, so it can come after the rest.

## 7. Camera

Two modes, picked in the view:

- **Game camera (default).** The spectated player's own BG2 scroll: `(XOffs, YOffs)`, which is `$E2-$011A`,
  `$E8-$011C`. This is exactly where their screen is, so the room or area scroll bounds hold automatically (the
  game applied them), and it's also the base their OAM coordinates are relative to, so sprites line up without any
  correction. The only thing lost is screen shake (`$011A`/`$011C`).
- **Centered.** Center on Link (`X+8, Y+12`), clamped to `Scene.Bounds`:
  - underworld: the room's quadrant layout (`roomData.fullSize`, the same table `Dungeon_AdjustForRoomLayout`
    uses), so the camera stays inside the quadrant(s) Link's part of the room allows;
  - overworld: the area's rectangle `AreaOrigin … +AreaSize`, minus the 256×224 screen.

  Use this when the sender's offsets are stale (no location message for more than 2 s; a player standing still is
  heard from only by the full location sent every 60 frames) or the user picks it.

BG1 can scroll differently from BG2 in some rooms (`$E0/$E6`: moving water, layer offsets). That isn't sent, so BG1
is drawn with BG2's scroll; this is listed in Limitations. Adding BG1's offset to the location message would be a
protocol change for every client, so leave it out of this work.

## 8. Drawing players

For every player whose location equals the spectated player's (the spectated player included), draw their last
`Sprites.list` if it's younger than about 250 ms and `!isBadTimeToDraw()`:

- **Order**: the list is in OAM order, front to back, so draw it back to front within each priority plane.
- **Position**: screen x = `(oam.x | xbit8<<8, as signed 9 bits) + s.xoffs − camera.x`, and the same for y. Using
  `s.xoffs` (the sender's offsets when the list arrived) makes each player's sprites land where that player's own
  camera put them.
- **Tiles**, per chr (1 for 8×8, 4 for 16×16, with name table bit `b3&1`):
  - bound to fact `0x00` → 32 bytes at `tile*32` of that player's Link fact (`remoteLinkFact`);
  - bound to fact `0x01` → the follower fact;
  - unbound → a **common sprite chr table** built once from the ROM: the sheets the game keeps in the second half of
    name table 0 and in name table 1 for the captured chrs (shadow, ripples, grass, sparkles, dust, carried objects;
    see `captureTables`). They're decompressed with `spriteSheet`. A chr in neither is skipped.
- **Palette**: `ppp` + 8 from the player's `Sprites.palettes` if received, else from the ROM's default sprite
  palettes (Link's palette by their armor from the SRAM shadow `$7EF35B`; sword and shield by `$7EF359/$7EF35A`).
- **Plane**: `S0..S3` from the attribute's priority bits `oo`, palette indices 0 = transparent, with sprite palette
  index ≥ 4 remembered for color math.

The spectated player is always drawn, even when they're alone in the room.

## 9. Compositing

Each pixel of the 256×224 frame takes the first opaque plane in Mode 1 order, front to back (BG3, i.e. the HUD,
isn't drawn):

```
S3, BG1hi, BG2hi, S2, BG1lo, BG2lo, S1, S0, backdrop (CGRAM 0)
```

(Mode 1's BG3 planes sit between S1 and S0 and in front of S3; the HUD isn't drawn, so they're left out.)

Color math, from the scene's effect:
- underworld effect 3: BG2 drawn over BG1 (swap the BG1/BG2 planes in the order, as `roomGfx.render` does);
- effects 4 and 7: BG2 goes to the subscreen instead. Main pixels from BG1, the backdrop, or sprites with palettes
  4–7 are averaged (4) or added (7) with the subscreen pixel, as today, and sprites with palettes 0–3 aren't;
- overworld overlays: their subscreen and add/half from 6c.

Without HDMA and windows, the mosaic and the fades aren't drawn. Limitations lists them. Dark rooms are drawn with
the game's color math (18).

## 10. Frame loop and transport: one websocket per view, 60 fps each

All 8 views run at 60 fps. Each view is its own pipeline from the player snapshot to the browser, so views render
in parallel and a slow one never holds up the others.

- **Endpoint**: `/ws/spectate/{view}`, one binary websocket per view (view 1..8). The view exists while its socket
  is open: opening it registers the view with the game (which adds its player's sector, 2.6), and closing it removes
  the view and, if no other view needs it, the sector. Control messages from the browser go over the same socket as
  small JSON text messages: `{player: name}` (repoint), `{camera: "game"|"centered"}`. Nothing for spectating goes
  over the main `/ws/` channel.
- **Local players**: with several local players in one o2 (MULTI_PLAYER_PLAN.md), each has their own game, server
  connection and spectator setting, so the socket takes `?p=<id>` (the first player without it) and opens the view on
  that player's game; views 1..8 are per player. The Spectate views are one section of the page, below the selected
  player's tab and its map, not part of a tab: it is served by one local player's game (a spectator, else one connected
  to the server, else one with its SNES connected, else the first with ALTTP loaded) and adds that player's id, so each view's socket is open once
  whichever tab is selected. (In each tab, switching tabs reopened every view, and a second socket for an open view
  is refused with 409, which left the views black.)
  The grid lists the local players with a SNES connected, whether or not they're connected to the server (their
  views are drawn from their own games, `peerSelfNamed`), and hides those without one, even when the server lists them.
- **Per view, three goroutines**:
  1. *Wake*: subscribes to snapshot changes (2b) of its player and of the players in that location, and coalesces
     them into a "dirty" flag.
  2. *Render*: on a 60 Hz ticker, if dirty, renders a frame from the latest snapshots and the scene into one of two
     reused `[256*224*4]byte` buffers, and puts it in a one-slot mailbox (the newest frame replaces an unsent one).
     A frame that's byte-identical to the last one sent is dropped. Scene loads are async (5), so this never waits
     on the emulator.
  3. *Write*: takes the mailbox and writes `u32 seq, u8 status (ok | loading | not in game | no player | needs
     multi-sector server), u16 area or room, u8 module`, then 229 KB of RGBA. If the socket is slow, frames are
     dropped instead of queued, so latency stays at one frame.
- **Why this holds 60 fps for 8 views.** A frame is about 1,900 BG tiles (33×29 visible tiles per BG, two BGs) of 64
  pixels each, a few dozen sprites, and a 57,344-pixel composite over 9 planes. That's roughly 0.3–1 ms of Go per
  frame. 8 views × 60 fps = 480 frames/s, which is about 0.15–0.5 of one core, spread over GOMAXPROCS by the
  per-view goroutines. Renderers share only immutable data (snapshots, scenes, the ROM's chr tables), so there are
  no locks on the hot path. The one serialized resource is the loader's emulator, used only when a view enters a
  room or area not in the memo (a few ms, once). If that ever shows up, a second loader emulator can be added.
  Bandwidth is 8 × 60 × 229 KB ≈ 110 MB/s over loopback, which is well within what local TCP carries.
- **Pacing**: players send about one sprite and location update per game frame (60 Hz), so a view renders at the
  player's own frame rate and doesn't need to interpolate. When nothing changes (paused, a menu), nothing is sent.
- **Benchmarks** go in with the renderer: `BenchmarkFrame` for an underworld room and a large overworld area with 4
  players' sprites, and a test with 8 views in parallel that checks 60 fps is held on the CI machine with room to
  spare (frame time under 4 ms each at the 99th percentile).
- Rendering stays in Go because the ROM-derived data, the emulator and the player state live there. The browser
  only blits the frame.

## 11. Web UI: the Spectate page

- When the game is in spectator mode, `GameViewALTTP` shows `SpectatePage` instead of the player controls (no
  items, sync settings or warp). The world map stays, and highlights every spectated player in their view's color.
- **Grid of views**: 1 to 8 `SpectateView` tiles, laid out 1×1, 2×1, 2×2, 3×2 or 4×2 depending on the count and
  the window width. "Add view" adds a tile and asks for a player; each tile has a close button and an expand button
  that shows it alone until it's collapsed again.
- **Each view**:
  - its own **player picker** (a select of the group's players from the existing players view model; spectators
    never appear there, since the server hides them). Players already shown in another view are marked, but can be
    picked again.
  - a **canvas**: 256×224 with `image-rendering: pixelated`, scaled to fit the tile (integer scale when it fits).
    Each view's socket is read in its own **Web Worker** that draws into the canvas through
    `transferControlToOffscreen()` (`putImageData` of the RGBA frame). Receiving and blitting 8 × 60 frames a second
    then never runs on the page's main thread, and the views run in parallel in the browser too.
  - a **caption**: player name, location (`roomnames.ts`), module, "loading…" and stale badges, and "‹name› left"
    while the player is gone.
  - a **camera** toggle: Game / Centered.
- Opening a tile opens its `/ws/spectate/{view}` socket and closing it closes the socket. A socket that drops
  reconnects with backoff and sends its player and camera again.
- The list of views (player name and camera mode for each) is saved in localStorage, so the page comes back the same
  after a reload or reconnect, and a view whose player rejoins starts showing them again.

## 12. Order of work

1. Server: spectator joins, set-sectors, broadcast-sectors, and their tests (1, 1b, 1c). Deploy behind the ack
   flags, so old o2 and alttpo versions are unaffected.
2. o2 protocol, setting, send gate, sector sets, the receive filter and the no-send test (2). From here a spectator
   can sit in a real group, invisible and silent, in the sectors of several players.
3. Multi-sector sends and transitions: o2's target-set plumbing (2a), then 2c in o2 and alttpo (alttpo on its
   `esync` branch), with the compat test.
4. Keep palettes and follower chrs (3).
5. Layer refactor with golden hashes (4).
6. On-demand loader (5), player snapshots and views (2b), and the per-view `/ws/spectate/{view}` pipeline (10)
   showing each view's room or area under the game camera, in the grid, with the frame benchmark.
7. Sprites and compositing (8, 9).
8. Overlays (6a, 6b) with the game-routine checks.
9. Centered camera and bounds (7), the Spectate page's polish (11).
10. Overworld overlays (6c).
11. End-to-end check with bsnes-headless (see the memory "alttpo AngelScript compile check" for scripted runs): one
    player in a real game, a spectator o2 next to it, and the spectator's frame compared with the emulator's frame
    for the same game frame, with enemies, the HUD and BG3 masked out.

## Limitations (accepted)

- Enemies, bosses, items dropped on the floor and ancillae not in a player's OAM list aren't drawn for players whose
  client doesn't send its whole OAM table (19), nor while the server doesn't support watching; randomizers' own HUD
  parts aren't drawn, and the HUD's item box is empty for players who don't send their selected item (20). The item
  menu, text boxes and the file select are drawn only for o2 players that are watched (21); the overworld and
  dungeon maps, the intro, the attract mode and the credits aren't (the last three are title cards).
  A room's other objects (crystal switches, statues, NPCs, keys) are drawn as the room loads them (15), not as they
  move afterwards, and the overworld's NPCs aren't drawn.
- Screen transitions draw the room or area being entered beside the one left once its scene has loaded (a few ms
  after the scroll starts, the first time).
- BG1 scrolls with BG2 for players whose client doesn't send BG1's offsets (15), and a dark room's lamp cone faces
  down for them (18); no screen shake; no HDMA effects or mosaic. BG3 isn't drawn (its offsets are kept in the snapshots). Fades follow the module
  (16), not the player's brightness or palette filter (the overworld's warp tiles and mirror wash to white and back
  on the game's frames): the iris is drawn as a fade, and the dungeon's stairs, warp
  pads, falls between floors, game over, save and quit and the mirror warp from Agahnim aren't faded.
- A view opened while its player is in an area that keeps part of the last area's palette (16) shows that part as
  the loader has it until the player enters an area that loads it.
- Room state that only lives during a visit and isn't saved (a switch just pressed) is drawn as the room loads;
  chests, keys, opened doors and trap doors are drawn from the player's room state messages (15). Trap doors snap
  open or shut rather than animate.
- A spectator needs the same ROM as the players (it loads rooms from it); with a different ROM the view is wrong in
  the ways the map is.

## Decisions

- A spectator can't create a group: joining a group with no players gets `P5NakNoGroup`, and o2 retries every few
  seconds.
- At most 16 spectators per group, on top of the player slots.
- Players aren't told who is spectating; since 19 they're told how many clients watch them (spectators and players'
  views alike), so that they send their whole OAM table only then.
- At most 8 sectors per client and 8 sectors per broadcast-sectors (`p5MaxSectors`), so at most 8 views per spectator.

## Status

- [x] 1. Server (o2-server `p5spectator.go`, `p5spectator_test.go`).
- [x] 2. o2 protocol, setting, send gate, sector sets, receive filter (`games/alttp/spectate.go`, `net.go`) and the
  no-send test (`spectate_test.go`: three players through two rooms, two areas and a group reset; run restore isn't
  in the script, but `requestRunRestore` returns when spectating).
- [x] 3. Multi-sector sends (`makeSectorMessageTo(locations...)`, `frameBatch` by target set, broadcast-sectors) and
  transitions in o2 and alttpo (`esync`), with `TestAlttpoCompat_TransitionSeenByBothRooms`. Two differences from 2c
  as written: o2's sector during a transition is the reported location (o2 never had an actual location), so o2 now
  keeps the WRAM location in `Game.actualLocation` for the sprite targets and leaves its other sector messages where
  they went; and while the sprites go to two sectors, the sector extras go in a packet of their own to the actual
  sector instead of sharing the sprite packet, so the old room never gets the new room's state. alttpo is
  compile-checked; the two-emulator try across a room and an area scroll is still to do.
- [x] 4. Palettes (`Sprites.palettes`, `palMask`) and follower chr bindings ($20-$3F) kept; `remoteFollowerFact`, and
  `spectateFetchFacts` fetching the watched players' and their roommates' facts (none when the hash matches the ROM's).
- [x] 5. `underworldmap.Scene`, `Plane.DrawTile` (one tile drawer, clipped, 0 transparent), `Layers` (BG1/BG2 by
  priority) and `compose`; the room and area images are drawn through them. `TestRenderGolden` checks the hash of every
  room and area image of the three test ROMs (1035) against `testdata/render_golden.txt`, written before the refactor.
- [x] 6. `underworldmap.Loader` (own emulator, the player's room/area flags and progress written after each snapshot
  restore, scenes memoized by `SceneKey` and loaded on its own goroutine), `Scene.DrawView` (rooms wrap at 512 like the
  PPU, areas clip to their rectangle); `games/alttp/spectate` (`Hub`, immutable `PlayerSnapshot`s in a `Roster`
  published by the game loop, `View.Run` with render and write goroutines, 3 buffers and a one-frame mailbox, identical
  frames dropped); `/ws/spectate/{view}` (`webui/o2/spectate.go`); the Spectate page with a worker-drawn canvas per
  view. Frames are ~0.2-0.3 ms (`BenchmarkFrame`); `TestEightViewsAt60` measured p99 1.8 ms. The stale state is a bit
  of the status byte (`StatusStale`) rather than a status of its own.
- [x] 7. Sprites and compositing. Players' sprite lists, chr bindings, palettes and facts are in the snapshots; sprites
  are drawn back to front into one plane that keeps each pixel's priority, since on the SNES a sprite earlier in OAM
  hides a later one whatever their priorities (four separate planes would get that wrong), then composed in Mode 1's
  order. Unbound chrs $40-$FF come from tables built from the ROM's sheets as `LoadCommonSprites` does (misc sheet
  $0A/$01/$0B, sheets 6 and 7); the loader's emulator doesn't fill OBJ VRAM. Palettes a player hasn't sent come from
  the scene's CGRAM rather than ROM defaults by armor. With 4 players' sprites a frame is 0.2-0.4 ms; 8 views p99 ~2 ms.
  `TestEightViewsAt60` checks p99 under a 60 Hz frame by default and under 4 ms with `O2_TIMING_TEST=1` on an idle
  machine; `go test ./...` running the other packages at the same time pushed p99 to 5-8 ms.
- [x] 8. Overlays: `Scene.SetMap16` (an area's map16 change, 4 map8 words on BG2) and `Scene.SetManip` (revealed
  objects, moved and fallen push blocks), with the room's slots read at load (`Scene.Manip`). The views apply the other
  players' logs for the area in index order and then their player's, and their player's manipulable objects in their
  room. Checked against the game: `TestMap16OverlayMatchesGame` calls `Overworld_DrawMap16` in the loader's emulator
  and compares the stripe it queues; `TestManipOverlayMatchesGame` calls `RoomDraw_16x16Single` for 26 objects in 6
  rooms and compares the tilemaps.
- [x] 9. Centered camera (`Scene.CenteredCamera`: Link at the middle, kept in the area's scroll limits or in the room's
  quadrant, or the whole room where its layout lets the screen scroll; `Scene.Room`/`FullSize` match the map's), used
  when picked or when the player's state is over 500 ms old. Page: each view has a colour (tile border, ring around
  its player's dot on the world map), the canvas is a whole multiple of 256 px wide when it fits. Not yet tried in a
  browser against a live group.
- [x] 10. Overworld overlays: the loader's emulator runs `Overworld_LoadOverlays2`, which leaves the overlay's map16 in
  $7E4000, the overlay number in $8C, TS in $1D and CGADSUB in $9A. Scenes keep the overlay apart from `BG`
  (`Overlay`, `OverlayOn`, `OverlayMath`) so the map's area images stay byte-identical (a new game's areas all have the
  rain overlay; the goldens didn't change). Views draw it on BG1 moving with BG2 (the game sets BG1's scroll to BG2's
  when it loads an overlay) on the subscreen, with CGADSUB's add/subtract, half and layer bits. Not drawn: the fixed
  colour (COLDATA) where the overlay is transparent, and the overlays' own drift. The Lost Woods canopy comes out
  bluer than expected; step 11's comparison with the emulator should settle whether its palette is right.
- [x] 11. End-to-end against bsnes-headless (`spectate/e2e_test.go`, skipped without the emulator, the US ROM and
  `alttp-us.srm`; driver in `util/bsnesheadless`). The player is snapshotted from the emulator's memory as their
  messages would carry it (location, scroll, save data, map16 log, OAM and palettes for the sprites) rather than
  through o2-server and alttpo; the network path is covered by the Hub tests. Results with the HUD turned off: Link's
  house, lit, with and without Link, and the area outside with the door the game opened (map16 log) are
  pixel-identical to the emulator's frames. The check found and fixed: the SNES shows BG line VOFS+n+1 on screen row
  n; most rooms show only BG2 on the main screen (BG1 on the subscreen or not at all, by $0414), which views now
  follow (the map's images still compose BG1 over BG2, unchanged); `underworldmap`'s room BG[0] is the PPU's BG2; the
  common sprite sheets are stored uncompressed (`TestSpectator_CommonChrsMatchGame` compares them with VRAM).
  Known differences: the opening's dark palette and lightning (palette filters; compared structurally, 0% besides
  the palette), the rain overlay's own drift (4.4% of pixels), the room's own sprites (the bed's blanket), and
  animated tiles. Still not done: a run with o2-server, alttpo and a spectator o2 together, and the two-emulator
  try of alttpo's transition change from step 3.
- [x] 12. Follow-ups after trying it on the Dark World's pyramid ($5B):
  - An area's overlay is one 512x512 quadrant: `LoadOverworldOverlay` decompresses one screen of map32 into the top
    left 32x32 map16 of $7E4000 and BG1's 64x64 tilemap repeats it. The views used all 64x64 map16, so the right and
    bottom halves were leftovers from the last area loaded (the forest tile right of the pyramid's sky).
  - BG1's scroll for the overlay: in $1B/$5B the game sets it from BG2's (`Overworld_SetFixedColAndScroll`) and moves
    it at half BG2's speed, clamped vertically to $600-$6C0, so it follows from BG2's scroll alone
    (`Scene.OverlayScroll`; checked against bsnes-headless's $E0/$E6 at four places). Other overlay areas still move
    BG1 with BG2. Below its sky, overlay $96 is solid colour 0x2A32; the pyramid's backdrop is black, so what shows
    through BG2's transparent pixels (the trees' outlines) is that colour, as in the rest of the Dark World.
  - Colour math is done on 5-bit components as the PPU does it, with the fixed colour (COLDATA, $9C-$9E,
    `Scene.FixedColor`) where the subscreen is transparent, never halved then. Frames use bsnes-as's default colours
    (`spectate.BsnesRamp`: `Program::updateVideoPalette` at gamma 150%, as snes9x-emunwa's bsnes colours); the end-to-end test compares with `LinearRamp`, as the emulator's screenshots are
    linear. The map's images are unchanged.
  - The Spectate page is a 4x2 grid of the group's players in index order, starting at the player the offset picks
    (‹ › by one, « » by a page, or a number); each view keeps its camera and can be shown alone. Players' views have
    no picker.
  - A player can watch the others too ("Watch other players" on the player's page). While views are open the player
    is in its own sector first and then its views' players' sectors, up to 8 (`localSectors`); a view whose player
    didn't fit shows `StatusTooManyPlaces`. The player's own game is unaffected: every sector message names its room
    or location, and what uses it checks that against the local player's. The local player isn't shown in the grid
    (`PlayerViewModel.Local`). `TestSpectator_PlayerWatches` covers the sectors and relays.
- [x] 13. A player watches itself: the grid lists the local player too ("(you)"), and its view is drawn the way the
  others' views draw it, from what it sends. `sendBroadcast` hands each game packet the player sends to all, and each
  it sends to the sector of its place, to `spectateSelfSent`, which decodes it into `spectateSelf`, a shadow `Player`
  no game sync reads, with only the messages the views use (location and its compact changes, sprites, sprite chrs
  and palettes, SRAM, map16 log, manipulables; `deserializeWith`), all of which change only the player decoded into.
  Its Link and follower facts are the ones it uploads. Opening the view catches the shadow up as a player arriving
  does (`sendState.catchUp`: full SRAM, location and sprites go out once more), rather than waiting up to ~8s for
  the SRAM refresh as a newly joined spectator does. `TestSpectator_PlayerWatches` checks that a player's snapshot of
  itself is the same as another player's snapshot of it.
- [x] 14. Follow-ups after trying it in a group:
  - Screen transitions: players report the room or area they leave until the screen has scrolled, so the view drew
    that one alone (an area clipped to its rectangle left the rest blank; a room repeated itself). While the player is
    in a screen transition, the view finds the room or area under the part of the screen outside the one reported
    (`locationAt`, the underworld's 16-wide grid of rooms or the overworld's 8-wide grid of areas) and draws both, each
    within its own bounds (`Scene.DrawViewClipped`), with the palette and screens of the one entered, which the game
    loads before it scrolls. Checked against bsnes-headless scrolling from area $2C to $34 (`TestEndToEndAreas`: 0%
    but for the bottom line of the first frame, which the game hasn't streamed yet) and between the Sanctuary and the
    room above (`TestViewScrollingBetweenRooms`).
  - The pyramid's sky: `$7E4000`'s top map16 row is overwritten later in the area's load, so the overlay is now BG1's
    tilemap as the game uploads it: the loader's emulator copies `NMI_UpdateSubscreenOverlay`'s rows from $7F2000 when
    `LoadOverworldOverlay` asks for the upload ($17 = 4), as the real NMI comes in the middle of the load. The pyramid
    is pixel-identical to the emulator's frame.
  - Rooms load through the entrance the underworld map drew them with (`Hub.SetRoomEntrances`, from
    `underworldmap.Shared`'s `Room.Entrance`), and through the player's only for rooms not on the map yet. o2 never
    sent its `DungeonEntrance` (always 0, Link's house's graphics); it now sends `$010E` as alttpo does.
  - Animated BG tiles: scenes keep the 3 frames (`Scene.AnimChr`, from $7EA680; VRAM word $3B00 in the underworld,
    $3C00 in the overworld) and views draw the frame of the wall clock's game frame, changing every 9 frames ($17
    for overlays $B5 and $BC), rendering on while one shows. The emulator's VRAM goes through the same 3 frames.
  - Players' other sprites: unbound chrs $26-$2F and $36-$3F (arrows, the boomerang; `IsStaticChr`) are drawn from
    sprite sheet 0, as `LoadDefaultGraphics` loads them. o2 players capture their sparkles, dust, projectiles and
    carried and thrown objects whenever they're in game, not only while another player is in the same place, since
    spectators watching them aren't known to them (alttpo always sends them).
- [x] 15. Room state, BG scroll and more sprites:
  - Crystal pegs and switches follow the player's crystal switch state (`$7EC172`, from the WRAM message they send in
    the dungeon). The game copies the pegs' 8 tiles to VRAM word `$3D00` from `$7EB340`
    (`LoadAuxiliaryWRAMGraphics`, which the loader's emulator now runs at startup) in the order the state says, and a
    room loads with state 0's; scenes keep the tiles with the other state's order (`Scene.PegChr`, per animation
    frame) for rooms that show the pegs, and views draw with them (`Layers.Crystal`).
  - Chests opened, keys taken and doors unlocked or bombed open show at once: the snapshot's save data has the
    player's current room's flags as the game will save them when they leave (`spectateSRAM`: `$0403` from the room
    state message 0x0F shifted 4 bits down, the top 4 bits of `$0401` from 0x10 in the word's top bits), so the scene
    key changes and the room reloads with them. Scene keys of rooms include the progress bytes too (NPCs check them).
  - The location message ends with BG1's (`$E0 - $011A`, `$E6 - $011C`) and BG3's (`$E4`, `$EA`) scroll offsets, and
    location changes carry them in mask bits `$10-$80`. Older clients skip both by the message's length and read the
    first four bits only; a location without them leaves `BGOffsValid` false. o2 and alttpo send them; views draw a
    room's BG1 (`$7E4000`) and an area's overlay with BG1's own scroll when a player sends it
    (`TestLocation_BGOffsets`, `TestSend_BGOffsetsAsLocationChanges`).
  - The item Link holds up and the one rising from a chest (ancilla `$22`, chrs `$24-$25`/`$34-$35`, which the NMI
    uploads every frame from `$7EBD40`) are captured (`captureReceipt`) and sent in a new message, `MsgSpriteTiles`
    (0x25): the sprites and their tiles. A new type, so that older clients, which would draw those chrs from their
    own VRAM, skip it. Views draw them in front of the player's other sprites; alttpo sends and draws them too. o2
    players don't draw them in game (no VRAM slot for them).
  - Room objects: for the sprites a room loads that aren't enemies (pull and crystal switches, statues, NPCs, keys,
    the grate, plaques; `objectSpriteTypes`), the loader's emulator loads the room's sprite sheets and runs
    `HandleAllSprites` for three frames with each alone and the screen centered on it, keeping the OAM entries it drew
    (`Scene.Objects`, `Scene.ObjChr`). Views draw them behind the players, crystal switches in the state's palette.
    Link's house with Link is still pixel-identical to bsnes-headless; screenshots without sprites are compared
    without them (`noObjects`).
  - Trap doors (shutters, door types $18 and $44) open or closed by the player's `$0468` from the room state message
    0x0F: the loader's emulator runs `OperateShutterDoors`' last step with `$0468` = 1 and then 0 after the room loads
    and keeps the tilemap words that differ (`Scene.Shutters`, 12 per door); views draw one set or the other over the
    scene (`Scene.SetShutters`) while the player's state is of the room they're in (`ShuttersOpen`, `ShuttersRoom`),
    and the room as it loads (shutters closed) otherwise (`TestLoaderShutters`, `TestViewShutters`).
- [x] 16. Fades, opened doors and palettes carried between areas:
  - Screen blanks and fades (`fade.go`), by the player's module, submodule and subsubmodule (now in the snapshots):
    black while a room or area loads ($06, $08, $0A, the mosaic transition's $0E-$15, falling's loads), a fade out
    over the iris closing ($0F, a pendant's $13 from submodule 4; 36 frames, as the game takes), the palette filter
    (the mosaic's $0D, falling) or the brightness (a crystal's $16, the mirror in a dungeon), and a fade in over the
    iris opening ($10, $07 $0F) and the others. While the screen fades out or is black, the view keeps showing the
    player as they were before it began if their location has changed (`fadeState`).
  - The wooden doors of houses: `Overworld_UseEntrance` draws them open with `DrawPersistentMap16` and doesn't log
    them, so the map16 log never has them. Views draw the door under Link's feet open while their player's iris
    closes in the overworld (`doorUnderLink`, searching a couple of rows below as Link goes on walking), with the
    tiles read from the ROM's code (`findDoorOpenTiles`: $0DA4/$0DA6 in US ROMs, $0D9E/$0DA0 in JP ones).
    `TestEndToEndDoorOpens` checks every frame of the iris in a Kakariko house against bsnes-headless.
  - Palettes carried between areas: `Overworld_LoadPalettes` leaves a BG palette group as it was when the area's
    palette set has a negative entry for it, so the area east of the desert's south half ($3A) keeps the desert's
    sand colours. The loader's emulator notes which selectors (`$0AB4`, `$0AB5`, `$0AB8`) an area load writes
    (`Scene.PalKept`), and views copy the groups an area keeps from the last area they drew for the player
    (`Scene.CarryPalette`). The view of a scroll from $30 into $3A was up to 15% off the emulator's; it is now
    pixel-identical (`TestEndToEndDesertPalette`).
- [x] 17. Special areas ($8A $80 and up): `AreaParent` folded them into the area of their number less $80, so under
  the bridge ($80) drew as the Lost Woods. The game enters them from an area by a tile (`CheckForSpecialOverworldTrigger`)
  as an underworld exit's area, from a room of $0180 and up, with the main tileset of the area left. Area $80 has
  two of them side by side, the Master Sword's grove ($180, x < $100) and under the bridge ($181), so their scene key
  is the room the player's X picks (`SpecialAreaAt`; $182 Zora's waterfall in $81, $189 in $88). The loader's
  emulator loads the area they're entered from, then runs module $0B from submodule $18 a frame at a time with
  `DoNMIUpdates` (the graphics it uploads over frames) until it's back at submodule 0. Under the bridge, BG1 (the
  bridge's shadow, overlay $94) is $100 below BG2 (`OverlayScroll`). `TestEndToEndSpecialAreas` enters the three
  from their areas in bsnes-headless: under the bridge is pixel-identical, the grove (with BG1's scroll, for the
  fog's drift) and Zora's differ only in the bottom line.
- [x] 18. Dark rooms, the aspect ratio, and watching oneself for free:
  - Dark rooms (`spectate/dark.go`) as the PPU shows them, so a view never shows more of a dark room than its player
    sees: color math $B3 subtracts the fixed colour, grey at `kLitTorchesColorPlus[torches lit]` (31, 8, 4, 0), from
    BG1, BG2, the backdrop and sprites of palettes 4-7 (Link's is 7), and sprites of palettes 0-3 are drawn as they
    are. With the lamp ($7EF34A) and no torch lit, BG1 is on the subscreen with the room's lamp cones
    (`RoomDraw_LampCones`, which the map's emulator still skips but the views' loader draws), and the player's BG1
    offsets (`OrientLampLightCone`'s) put the cone in front of Link; without them it faces down. The scene keeps
    `LightsOut` ($7EC005) and the torches the room lights as it loads (`LitTorches`, $045A), and the players' own lit
    torches come from their torch messages (`TorchesLit`); the views also draw those torches lit: the loader lights
    each torch the room loads unlit with the game's `LightTorch` and keeps its tiles (`underworldmap/torches.go`,
    `Scene.SetTorches`). Room $104 is lit once the uncle left (progress flag $10).
    `TestEndToEndDarkRoom` is pixel-identical to bsnes-headless in the castle's secret passage ($055, 2 torches lit
    by the room) and the cave $0F0, with and without the lamp, and with Link.
  - The Spectate page's "aspect" picks 8:7 (square pixels, the default) or 4:3 (the TV's shape), saved in
    localStorage; canvases keep a whole number of screen lines per line.
  - Watching oneself costs no bandwidth: a view opening on the local player used to send everything again to the
    group (`sendState.catchUp` forced the newPeer refreshes). `spectateSelfCatchUp` now serializes the location,
    save data, room state, map16 log and the sprite palettes already sent straight into `spectateSelf`.
  - Watching oneself works out of a group too (not connected, or not joined yet): `sendPackets` still builds the
    frame's messages while a view shows the local player, and `send` decodes them into `spectateSelf` instead of
    sending them; the views' roster has no sectors then, and the page lists the player from `game/self` (the players
    list leaves it out without an index). `TestSpectator_SelfOffline`. `spectateSelf` keeps the pot shuffle tables
    the SRAM message carries (`TestSpectator_SelfPotTables`; it had none, and every SRAM message with them failed).
- [x] 19. The whole OAM table, paid for only while someone watches (`games/alttp/fulloam.go`, o2-server's
  `p5watch.go`):
  - Protocol: set-watching (`0x0D`: `seq u8, n u8, n × index u16`, at most 8, acked by watch-ack `0x8C`), which
    spectators may send too; broadcast-watchers (`0x0E`: data relayed as relay-all to the clients watching the
    sender); watched (`0x8D`: `watchers u16`) to a player that joined with `JoinWatchable` whenever its count
    changes, and the count after the times of its echo-replies; `AckWatch` in the join-ack. A player watching itself
    doesn't count. `Hub` does the same for the tests (`TestHubWatching`, o2-server's `TestP5Watching`).
  - o2 sends the indexes its views show but its own (`tickWatch`), never an empty set until it watched someone.
  - The patch copies the OAM buffer, its extended attributes, the scroll offsets and the 4 sprite sheets of OBJ name
    table 1 (`$7EC2FC`) to SRAM `$707C20` after the module and before remoteFrame, behind `gateFullOAM` and a time
    check (about 840 cycles; 12 with the gate off). o2 sets the gate while it's watched or a view of its own shows
    it, reads the copy in 3 reads only then, and sends `MsgOAM` (0x27: scroll, sheets, the entries on screen) with
    the palettes they use to the watchers, when it changes and every 8 frames, at once to a new watcher; a view of
    its own decodes it without sending it (`TestFullOAM_OnlyWhileWatched`: the same bytes sent with the view as
    without).
  - Views draw a fresh OAM table in place of the player's Link sprites and the room's objects: chrs $00-$3F by the
    player's bindings, $40-$FF from the common chrs, name table 1 from the sheets the message names, decompressed
    from the ROM (`spriteSheetChrs`, checked against the game's own `InitializeTilesets`; tests without a game use
    the loader's, `Loader.ObjChrOf`). The sheets depend on the areas before (a sprite set keeps the last sheets where
    it names none), which is why they're sent rather than loaded with the scene. `TestEndToEndFullOAM` is
    pixel-identical to bsnes-headless with every sprite, enemies included, in three areas and a castle room.
  - Rupees are chrs $0B/$1B, which NMI_DoUpdates uploads every frame from the 3 frames of their spin at $7EB280
    (sprite sheet $60, tiles 0-2 and 16-18, high), so they aren't in the common chrs. Views draw them from those
    frames (`Hub.SetRupeeChrs`, `Game.rupeeChrs`), timed by the view's game frame as the animated BG tiles are
    (14/4/6/16/6/8 frames each, kLinkDmaCtrs0), and keep rendering while one shows. The spin's phase isn't sent, so
    it doesn't match the player's. Still drawn from nothing: the other NMI-uploaded chrs of $00-$3F that a whole OAM
    table can use, push blocks' $0C/$0D/$1C/$1D ($7EA480) and the floor items' $24/$25/$34/$35 ($7EBD40).
- [x] 20. The vanilla HUD (`spectate/hud.go`): views build BG3's HUD tilemap as the game's `RebuildHUD` does (the
  magic meter, half or quarter magic, the selected item's box, rupees as counted up, bombs, arrows, silver arrows,
  keys in a dungeon, hearts) from the player's save data ($7EF340-$7EF37B, sent every 16 frames where it changed) and
  their selected item, and draw it with the HUD's 2bpp chrs and palette from the ROM (`Hub.SetHUD`, from the debug
  page's `hudGfx`) in front of everything, as BGMODE $09 puts BG3's priority tiles. The selected item ($0202) isn't
  in the save data: the patch's whole-OAM copy has it (`fullOAMItem`), and the watched player sends it to its
  watchers as a WRAM message (`MsgWRAM`, `$0202`; alttpo skips WRAM values other than the crystal switch's) with its
  OAM table when it changes and every 64 sends. A new watcher now catches up on the palettes and item at once even
  after the player's own view closed (`sendFullOAM` forgot its audience only while someone watched).
  `TestEndToEndHUD` is pixel-identical to bsnes-headless's HUD rows in five states (no items; the bow; silver arrows,
  half magic and 999 rupees; a bottle; the mirror with keys in a dungeon); `TestFullOAM_OnlyWhileWatched` checks the
  item reaches a watcher's view and the player's own. Not drawn: the floor shown on entering a dungeon, the super
  bomb's countdown, the hearts' refill animation, the item menu and dialogs.
- [x] 21. The item menu, text boxes and the file select, and no camera picker (`underworldmap/menus.go`,
  `underworldmap/fileselect.go`, `spectate/menus.go`, `spectate/ppu.go`, `games/alttp/menustate.go`):
  - Views always show the player's own camera (the Game/Centered picker and the centered camera are gone; a stale
    player keeps their last scroll). Empty places in the grid are tiles the size of a view. Modules views don't draw
    show a title card over black (`StatusTitleCard`): INTRO ($00), ATTRACT ($14), loading the game ($05), the
    Triforce room ($19), the credits ($1A), and the file select's modules until their state came.
  - Drawn with the game's own code in emulators of the hub's (`underworldmap.Menus`), found through RunInterface's
    table of Module0E's submodules in any version: the item menu (`ItemMenu`: BG3's second screen, from the save data
    and $0200-$0207, $040C), text (`TextSession`: each view follows the player's messages, drawing on between their
    states and catching up as their game did: A held through waits, pressed where the text stopped short, directions
    to make the choice; a session that starts at a choice draws the message it was made in first, which o2 keeps), and
    the file select's modules (`FileSelect`: an emulator that keeps the sprite sheets runs from the title screen's PPU
    setup through the menu into the player's module, pressing A where they chose, then a frame at their cursor; drawn
    by a Mode 1 PPU renderer). Views draw BG3 as the game has it: the HUD on its first screen, the menu on its second
    at the player's BG3 scroll, the text box over the first with its tiles from $7C00.
  - Bandwidth: o2 reads these bytes only while it's watched and in the menu, and sends them in `MsgMenuState` (0x28)
    to its watchers alone: the item menu on change (its flashing timer is counted on by views), the text on a change
    of message, window, render state or choice and its progress at most every 4 frames, the file select's cursors on
    change and the save slots' shown parts (25 bytes each) when they change. In modules that aren't synced, where
    o2 sent nothing at all, it now sends its watchers the module too.
  - Checked against bsnes-headless: `TestMenusItemMenuMatchesGame` and `TestMenusTextMatchesGame` word for word
    (tilemaps and text tiles, with choices), `TestEndToEndMenus` and `TestEndToEndFileSelect` pixel for pixel (the
    menu opening, open and closing; a message and its choices; the file select's menu, copying, erasing and naming).
    Known differences: the title screen's leftover colours in sprite palette 5's left half (a file's sword and
    shield in the file select); during a dialog the game stops the animated BG tiles, views don't; states read in
    the middle of a lagging frame (a text scroll) are drawn a frame later.
  - A randomizer's own text (z3randomizer's DialogOverride: the dungeon item notices, "This is a small key to Desert
    Palace", hints) is read from its buffer ($7F5700) while its flag ($7F5035) is set, in place of the message the
    game decompressed (message 0). Both are found in the ROM (`underworldmap.FindAltText`); o2 reads them in text
    while watched and sends the flag and the text up to its $7F in `MsgMenuState` space 3, and the view's session
    writes them before the message starts (`TextState.Alt`). `TestMenusAltText` (a DR ROM in `ALTTP_RANDO_ROM`)
    draws messages given as that text as the game draws them. An o2 older than this rejects space 3.
- [x] 22. Every local player is "local": with several local players in one o2 (MULTI_PLAYER_PLAN.md), the views'
  game drew only its own player from what it sends; the others came through the server like remote players, so
  their OAM tables and menus needed the server's watching. Now each game shares its player's name and its
  spectateSelf snapshot with the other local games (`games.LocalPeersUser`, `engine.Root.Games`; `peerShared`), makes
  them while any local game's views show it (`spectatesSelf`, so it copies its OAM table and reads its menus as if it
  watched itself), and wakes the games whose views show it (`peerKick`) when the snapshot changes. The views' game
  draws a local player from that snapshot in place of what it receives, and doesn't ask the server to watch it
  (`watchedIndexes`). The page marks every local player "(local)" (was "(you)" for the first only) and shows the
  ones out of a group too. `TestSpectator_LocalPeers`; `TestTwoGamesRunConcurrently` watches each other under -race.
- [x] 23. Items standing on the floor in the door and overworld randomizers (heart piece, boss heart, pot and enemy
  drops, bonk items): z3randomizer's keydrop/dynamic_si_vram.asm uploads each item's 2x2 chrs into a slot of the
  common sprite sheets the room or area doesn't use (FreeUWGraphics/FreeOWGraphics: a water warp's, a heart piece's...),
  so views drew those sheets' tiles (a water warp for the hammer in Spectacle Rock Cave). The OAM copy now carries
  the slots' items (DynamicDropGFXSlots, $7E07F1, 15 bytes; one more DMA, the copy's budget 940 cycles), sent to
  watchers as WRAM values when they change, only for ROMs that have the slots. Views find the slot tables,
  StandingItemGraphicsOffsets, ItemReceiptGraphicsROM and DecompressAllItemGraphics in the ROM by signature
  (`underworldmap.DropGfx`), run DecompressAllItemGraphics once to have BigDecompressionBuffer ($7F8000), and draw
  each slot's chrs from its item's graphics. `TestDropGfx` (the hammer's chrs as a DR game's VRAM had them) and
  `TestDrawOAM_DropSlots` need a DR/OR ROM in `ALTTP_RANDO_ROM`; `TestFullOAM_OnlyWhileWatched` sends the slots.
  Not covered: ROMs without the slots (DR 1.5.6 and older, VT) draw standing items with chr $24 from the item
  receipt buffer ($7EBD40), which views don't draw; the slots' overflow chrs.
- [x] 24. Star tiles, the game over, the file select from players and the name in text:
  - Star tiles and floor switches (room tags $21, $23, $34-$37, $39, $3A; $24 and $3B draw one overlay once): the
    views drew the room as it loads whatever the player stepped on. The loader's emulator draws each overlay the
    room's tags pick with the game's own `ApplyRoomHolesOverlay` (the switch's second overlay first, as a toggle
    starts at the first) and keeps the BG2 words each changes (`Scene.Holes`, `underworldmap/holes.go`); views draw
    the one the player's star switch message (0x0E: `$04BA`, `$04BC`, now decoded into `spectateSelf` too) names once
    the player toggled it in the room they're in (a timestamp of 0 is the room as loaded), and swap the star tiles'
    chrs $1ED/$1EE while `$04BC` is 1, as `Dungeon_RestoreStarTileChr` swaps them in VRAM (`Layers.Star`).
    `TestLoaderHoles`, `TestViewStarTiles`.
  - The game over's letters: `Death_Func6` loads half slot 15 (sprite sheet 5's first 32 tiles) over chrs $40-$5F,
    which views drew from the misc sprites. From submodule 6 (10 for a fairy in a bottle) to 13 they draw those chrs
    from the game over's (`Hub.SetGameOverChrs`); `TestSpectator_GameOverChrsMatchGame` compares them with
    bsnes-headless's VRAM after a death.
  - A player in the file select sends the group nothing, so a watching player's o2 let its time to live run out
    after about 4 s, dropped it from the views and the Spectate page's grid, and stopped watching it: its file select
    then never came. For the views a remote player is there while the server lists it (`spectatePresent`); one that
    went quiet is drawn only where it's watched, and the page lists those too (`game/away`).
    `TestMenuState_FileSelectWatchedByPlayer`, `TestSpectator_LocalPeerFileSelect`.
  - The player's name ($7EF3D9), which text shows (choosing where to start), isn't in the save data o2 sends the
    group, so views drew zeros: in the JP version (4 words) that is the name grid's first character 4 times. It goes
    to watchers with the text state in `MsgMenuState` space 4 (the save data from $7EF000), and snapshots put it in
    the save data the text is drawn from. Checked against bsnes-headless with the JP ROM in module $1B. An o2 older
    than this rejects space 4.
- [x] 25. The file select on JP 1.0 and on the randomizers built on it:
  - JP 1.0 has a submodule less in each of the file select's modules (no `FileSelect_UploadFancyBackground` /
    `NameFile_FillBackground` step): its menu is $01 $04, where the emulator waited for $05 and gave up, so views
    showed the title card (`romAddresses.fileSelectSteps`). Its slots are marked in use at $3E1 (the name is 4
    words), its deaths are at $401 and its name entry draws at VRAM $6075 with $1C00 (`saveMark`, `nameVRAM`,
    `nameAttr`, `nameBlank`; its character 0 is the grid's first, not a blank).
  - z3randomizer's file select (VT, door and overworld randomizers) shows the file's items, bottles, pendants,
    crystals, equipment, rupees, bombs, arrows and long name: o2 now sends $340-$38F, $3D9-$3E6, $401-$406 and $470
    of each slot and the long name at $500-$517 (`menuSaveFileSpans`, `menuSaveFileName`). Its checksum adds up its
    save data at $500-$14FF too, with the carries (`ValidateSRAM`, found by its code; `randoSaveSum`), and a file
    whose checksum is bad it replaces with its backup, so the emulator writes that checksum for such ROMs.
  - `TestFileSelectMatchesGame` runs on JP 1.0 too, and `TestFileSelectRandoMatchesGame` (ALTTP_RANDO_ROM) makes a
    file in the randomizer's game, gives it items and compares the file select with the game's: BG, OAM and CGRAM
    match, but for JP palettes the title screen leaves black that nothing on the screen draws with.
  - The graphics (found by comparing the chrs the screen draws with, which the tests didn't): JP 1.0 keeps its
    font compressed and its intro decompresses it into $7E2000, from which the file select copies it to VRAM; the
    emulator now runs `DecompressFontGFX` once. z3randomizer's file select has BG3 use BG1's chrs (BG34NBA $02, in
    `AltBufferTable`), where its font is, and the screen took BG12NBA/BG34NBA as fixed: it now takes them as the
    code writes them. Its NMI uploads Link's graphics from the bank in $BC (PlayerSpriteBank), which its init sets
    to $10 and the emulator now does too. The tests compare the chrs of every BG tile and sprite on screen with the
    game's VRAM; rendered with the views' `renderPPU`, the randomizer's file select matches bsnes's screenshot but
    for the colour ramp's rounding.
- [x] 26. The randomizers' shops' items (VT, door and overworld randomizers): z3randomizer's shopkeeper.asm queues
  each item's 2x2 chrs for the NMI as the shopkeeper spawns (`SetupTileTransfer`: the item's
  StandingItemGraphicsOffsets value on ItemGFXStack, $7ECB00, and VRAM $5C60 + 32 words per item, $5A40 for shops
  with ShopType's bit 4, on ItemTargetStack, $7ECB40), and draws the items with OBJ chrs $1C6/$1C8/$1CA, so views
  drew the room's sprite sheets' tiles there. The OAM copy now carries ShopId and ShopType ($7F5050) and the stacks'
  first 8 entries (3 more DMAs; budget 1024 cycles). The stacks keep their entries after the NMI empties them, so o2
  sends the shop's uploads (the lowest entry for each item's target) only while its player is in the shop's room
  (ShopTable's row for ShopId), as WRAM values at keys of their own (`spectate.ShopGfxKey`), 0s otherwise; views
  draw them with `underworldmap.DropGfx`'s `Upload`, which now exists for ROMs with shops but no standing item
  slots too. `TestShopGfx` runs the ROM's `SpritePrep_ShopKeeper` and `TransferItemToVRAM` for ShopTable's first shops
  and compares the VRAM with the chrs views draw; `TestDrawOAM_ShopGfx`, `TestShopUploads_OnlyInTheShop` (all
  ALTTP_RANDO_ROM; checked on VT, DR 1.5.6 and ORAVT ROMs). Not covered: something else queuing graphics in the
  shop's room before its items (a pot's item in DR) takes their entries; potions draw chr $1C0 from the room's sheets.
- [x] 27. The randomizers' HUD: views built the HUD with a copy of the vanilla game's `Hud_Rebuild` (zelda3's hud.c), so
  a player of a VT, door or overworld randomizer had the vanilla HUD drawn, not z3randomizer's (newhud.asm). That meant
  3-digit rupees, and no goal counter or dungeon item counts. The bottle icons were also wrong: z3randomizer changes the
  potions' and the good bee's bottom right tiles in `ItemIcons`. Views now run the ROM's own `RebuildHUD` (found by its
  code, `findRebuildHUD`) in the menus' emulator (`underworldmap.Menus.HUD`) from the player's save data, item
  selected, dungeon (`PlayerSnapshot.Dungeon`, $040C) and indoors flag, with z3randomizer's `UpdateHUDFlag` set, and
  draw the $7EC700 buffer it builds. The emulator gets the multiplier and divider (`emulator.Math`), which
  z3randomizer's `HexToDec` uses for numbers of 1000 and up. `hudTilemap` is drawn until the emulator is made.
  `TestHUDFromROM_Vanilla` (US and JP: the ROM's HUD is `hudTilemap`'s word for word), `TestHUDFromROM_Randomizer`
  (VT: 4 digits of rupees, the potion's tile), and `TestEndToEndHUD` now compares the ROM-built HUD with bsnes.
- [x] 28. The randomizers' lamp cone: views showed the lamp's cone in dark rooms only for players with the lamp. In
  z3randomizer's ROMs, `LampCheck` decides instead. It is called from `SetOverlayIfLamp`, the `JSL` replacing
  `LDA.b #$01 : STA.b $1D` at $01:F503. It also shows the cone without the lamp in the sewers when the seed says so
  (ALTTPR's `LampConeSewers`, the Door Randomizer's `LampCone`, both $B0:8038, which also has an "always" bit). Views
  now run `SetOverlayIfLamp` in the menus' emulator (`underworldmap.Menus.LampCone`, by the lamp and $040C) and keep
  the vanilla rule for other ROMs. `TestLampCone` (JP, VT, DR; the seed's byte off and on),
  `TestDarknessOf_RandomizerLampCheck`. Not covered: `LightConeModifier` ($7F50C4, WRAM that third-party tools set)
  is taken as 0.
- [x] 29. The overworld's layout from the ROM: which screens make up large areas was a copy of the vanilla game's
  OverworldScreenSizeFlag, which an Overworld Randomizer layout may change. `underworldmap.AreaLayoutFor` reads it
  from the code that loads it (`LDA.l OverworldScreenSizeFlag,X : STA $0712 : LDA.l ...HighByte,X : STA $0717`, $02:AB25
  US, $02:AA24 JP and the randomizers). The loader, the overworld map, views' scene keys and scrolling into the next
  area (`locationAt`), and the debug area warp use it. A table that doesn't tile into 2x2 blocks is taken as the
  vanilla one. `TestAreaLayoutFor` (US, JP, VT, DR; a moved large area read; a broken one falls back). The ORAV ROMs
  checked have the vanilla table. Not changed: the world is still taken from $8A's bit $40. OR sets $7EF3CA itself
  ($27:98C0 toggles it, $2A:94EC sets it from a table by area), but the game loads and views draw the area by $8A.
- [x] 30. The e2e tests on JP 1.0 and a randomizer (VT): the file select, menus, dark room and HUD tests also run on
  the JP ROM and the VT ROM with their saves when they're next to the repository (`e2eEachROM`). Every e2e test runs
  on another ROM with O2_E2E_ROM and O2_E2E_SRAM; `TestEndToEnd` skips a save that isn't at the opening. Running them
  on JP and VT found these bugs, now fixed:
  - The name entry's characters were scrolled from line 128, US 1.0's IRQ line. JP 1.0's IRQ is at line 56
    (`romAddresses.nameSplitLine`), so views scrolled the grid's top rows wrong while the player scrolled it.
  - z3randomizer's name entry takes 12 characters, placed by its `CharacterPositions` table (found from its `JSL
    GetCharacterPosition` at $0C:DC90). The first 4 are kept in the vanilla name and the rest in
    ExtendedFileNameSRAM. Views drew the vanilla JP name's 4 characters at the vanilla places.
  - A choice of item in a text (the pond's "pick something to throw in", RenderText_Draw_ChooseItem) keeps the
    message, so the text session never pressed toward the player's item and drew none. It now counts down
    `text_wait_countdown2` ($1CE9, now in `TextState.Wait2`) as far as the player's, then presses down until $1CE8
    is the player's choice. The game draws the item every frame once the countdown is over, and the session runs
    that frame too.
  The e2e harness itself had US assumptions: it waited for file select submodule $05 (JP's is $04), it sent views
  fewer save file bytes than o2 does, the snapshot had no $040C, and some tests gave the hub the US ROM whatever
  bsnes ran.
- [x] 31. The randomizers' item counter, players' sprites on the map, and scales:
  - z3randomizer's HUD draws the seed's total after the slash from `TotalItemCountTiles` ($7ECF00), which its
    `Init_PostRAMClear` fills; the menus' emulator now runs that part of the ROM's init (`findItemCountInit`). Outdoors,
    with the compass or map counters on, `NewHUD_DrawDungeonCounters` skips the item counter, and the game keeps it on
    screen because it updates the HUD with `RebuildHUD_update`, which doesn't copy the template; views now rebuild the
    HUD as indoors outside a dungeon, then update it where the player is (`findRebuildHUDUpdate`, `emu.callNear`).
    `TestHUDFromROM_ItemCounter`.
  - The world map draws each player's sprites where it drew dots: `/ws/spectate/map` (`spectate.MapSprites`) sends a
    player's sprite list drawn as the views draw it, cropped and placed relative to their coordinates, whenever it
    changes. While one is open the game publishes its roster (with the local player's `spectateSelf` and every
    player's facts) as for views, but joins no sectors, so a player in a place o2 doesn't hear sprites in keeps the
    last image sent, and one never heard from is a dot. The map draws them at the thumbnails' scale (a quarter of the
    game's pixels; on the game's overworld map image, a quarter of its pixels), and the zoomed-in view at its own.
    `TestMapSprite`, `TestSpectator_MapSprites`.
  - The map's size follows the page's width only, in whole multiples of its pixels where it fits (the overworld map
    image's 384, the area thumbnails' 1024, the room thumbnails' 2048), or at a scale picked (1x-8x, scrolling).
    Views have a scale too (1x-6x of 224 lines; views at a scale picked wrap).
  - Warp tiles and the mirror on the overworld (module $09 submodule $23, $2C bouncing back) wash the screen out to
    white and back as the game's palette filter does (`PaletteFilter_BlindingWhite`: every color component a step
    toward white, 31 steps, then back from white to the other world's colors), on the frames the US ROM shows each
    step in bsnes (every 2 frames from the 8th, spaced out by the lag of decompressing the other world's graphics;
    white from frame 94 to 121, the new area back by about 197), with the HUD's colors and sprite palette 5's second
    half left alone. Players report the area they warp from until subsubmodule 3 (frame ~178, when the colors are
    nearly back), so the view draws the same area in the other world from the first step back from white
    (`fadeState.otherWorld`) and loads it while the screen washes out. No waving HDMA. `TestFadeState_Warp`.
- [x] 32. Dialogs and NPCs drawn with the follower's chrs:
  - During a dialog, a received item's message or a telepathic tile the game stops the sprites, so the OAM table
    doesn't change and o2 sends it again only every 8 game frames (133 ms). Views drew it for 250 ms
    (remoteSpritesStale), which the lag frames of drawing a text box and the SNES's and the network's delays used
    up (150 ms between tables at real-time pace in the scenario harness, with neither), so views flickered to the
    room's objects in their first poses and no Link. The OAM table is now drawn for `oamStale` (600 ms). Checked in
    bsnes-headless that the patch copies the table on every game frame of a dialog.
  - Zelda in her cell and the sanctuary, the old man, the blind maiden and the crystal maidens draw with the follower's
    chrs ($20-$23, $30-$33, from dma_var6/7) while the player has no follower: their SpritePrep (the crystal cutscene
    for the maidens) runs LoadFollowerGraphics for a follower set just for it. Views bound those chrs only for a
    follower, so drew nothing. The whole OAM table's copy now has the sprites' states and types ($0DD0..$0E2F) and
    dma_var6/7; `npcFollower` picks the follower whose graphics the NPC loaded (Zelda $01; the old man $04; the
    blind maiden $06; a crystal maiden Zelda in dungeon 24, else $06) and o2 binds the chrs to fact 0x01 in
    MsgSpriteChrs while it's watched. `TestNPCFollowerChrs_MatchGame` (bsnes-headless: Zelda in the sanctuary, the
    bound tiles equal VRAM), `TestNPCFollower`; the copy's budget is 1200 cycles (381 measured + 785 DMA bytes).
  - Fix: MsgSpriteChrs sends only the rows the sent sprites use, and the NPC is in the whole OAM table, not among
    them, so the bindings never left o2 and views still drew no Zelda. `linkSpriteSync.npcChrs` makes
    `SerializeSpriteChrs` send the follower's rows too (`TestSerializeSpriteChrs_NPCChrs`).
