# Plan: several local players in one o2 instance

## Goal

One o2 process drives several SNES devices at once (e.g. two emulators, or an emulator and an FX Pak Pro), each one a
separate player on the server, without starting a second o2 on another port with `O2_CONFIG_NAME`. A single-player
user sees no difference: an existing `config.json` loads as player 1 and the page looks the same until a second player
is added.

## Where o2 assumes one player today

| Place | Assumption |
|---|---|
| `engine.ViewModel` | holds exactly one `dev` (SNES queue), one `game`, one `client.Client`, one `rom`/`nextRom` |
| `engine.SNESViewModel` | owns device detection *and* "the" connection; stops detecting while connected; `IsConnected` is global |
| `engine.ServerViewModel` | one host/group/password/player name/team, pushed into the one game via `game.Notify` |
| `engine.ROMViewModel` | one loaded ROM; `boot` uploads to `root.dev` |
| `Config` / `config.json` | one `snes`, `rom`, `server` block; `games` holds one config per game name |
| view names | flat: `snes`, `rom`, `server`, `game`, `game/players`, `game/notification/history`, `game/debug`, ... |
| `CommandRequest` | `{v, c, a}`: no way to say which player a command is for |
| HTTP endpoints | `/rom/patched.smc`, `/rom/underworld/*`, `/debug`, `/debug/gfx.json` call `CommandFor("rom"|"game", ...)` on the one root |
| `games/alttp` | ~220 `log.Printf` calls with no player tag; otherwise no mutable package state found (tables of names, the `factory` singleton is stateless), to be confirmed by a `-race` test with two games |
| web UI | `vm.snes`, `vm.game`, ... read straight off the single view-model map |

## Target design

### Engine: split the root from the per-player session

```
engine.Root  (one per process)
 ├─ device detection (all drivers, every 2s, always running)
 ├─ config load/save, view notifier, shared ROM (if shared, see Choices)
 └─ sessions []*engine.Session   (one per local player, id "1", "2", ...)
      ├─ dev snes.Queue + driverDevice
      ├─ client *client.Client      (own UDP socket, own player index on the server)
      ├─ game games.Game            (own Factory.NewGame instance)
      └─ SNESViewModel / ServerViewModel / ROMViewModel (per-session state only)
```

- Almost all of today's `ViewModel` becomes `Session` unchanged; `Root` keeps the view-model map and forwards.
- `Session` implements `interfaces.ViewModelContainer` for its game by **prefixing view names**: the game keeps calling
  `NotifyView("game/players", ...)` and the root stores/broadcasts `p/2/game/players`. No game code changes.
- Device detection moves to `Root`. The device list is published once (`devices`) and each entry says which session
  holds it, so player 2 can't open player 1's device. Detection keeps running while a device is connected (needed to
  connect a second one).
- Local players reach each other **through the server**, as any two players do; no in-process shortcut. Two local
  players in the same group just show up in each other's player lists.
- Add/remove player commands on the root: removing stops the game, leaves the server group and closes the SNES.

### Protocol between web UI and backend

- View names: root views stay flat (`o2`, `status`, `devices`, `sessions`); session views become `p/<id>/<view>`.
- `CommandRequest` gains an optional `"p": "<id>"`; binary commands get the same as a third Pascal string. A missing
  `p` means session 1, so the `/debug` page and any scripts keep working before they're updated.
- HTTP endpoints take `?p=<id>` (default 1): `/rom/patched.smc`, `/debug`, `/debug/gfx.json`. The underworld/overworld
  map streams are keyed by ROM, so they only need `?p=` if ROMs are per player.

### Configuration

```json
{
  "version": 2,
  "shared":   { "rom": {...}, "server": {"hostName": "...", "groupName": "...", "password": "..."} },
  "sessions": [
    { "snes": {"driver": "...", "device": "..."}, "server": {"playerName": "...", "team": 0}, "games": {"ALTTP": {...}} },
    { ... }
  ]
}
```

- A version-1 file loads as `sessions[0]` and is rewritten as version 2 on the next save.
- Exactly what lives under `shared` depends on the sharing choice below.
- `O2_CONFIG_NAME` / port-based config names keep working (a separate o2 instance still gets its own file).

### Logging

Each session gets a `*log.Logger` with a `[p2] ` prefix writing to the same log file. Engine code uses it right away;
`games/alttp` gets it through a new `ProvideLogger` and its `log.Printf` calls are replaced mechanically
(`log.Printf` → `g.log.Printf`) in its own commit. Until then, game lines from two players are interleaved untagged.

## Phases

1. **Engine split** — `Root` + `Session`, view-name prefixing, `p` on commands and endpoints, config v2 with
   migration. UI still shows session 1 only (reads `p/1/*`). Tests: config migration; two sessions against two `mock`
   devices with the race detector; two alttp games running side by side in a scenario test.
2. **Devices** — shared detection, "in use by player N" on each device, add/remove session commands.
3. **Web UI** — the layout picked below.
4. **Logging** — per-session logger through `games/alttp`.
5. **Debug page** — player selector (`?p=`), so the debug tools target the right SNES.

## Choices

### A. UI layout

1. **Tabs per player + summary strip.** A row of tabs `Player 1 | Player 2 | +`; each tab is today's page for that
   player. Above the tabs, one line per player with the SNES/Server/ROM/Patch GO lights, so a NO GO on the hidden
   tab is still visible. Small UI change; you can't watch both game views at once.
2. **One browser window per player.** `/p/2/` serves today's page scoped to player 2; the main page gets a player
   switcher and an "add player" button. Least UI work, and two windows side by side show everything, but it's one
   window per player to arrange.
3. **Shared settings + a row per player.** Server and ROM sections once at the top; then a table with one row per
   player (device + Connect, name, team, color, GO lights, remove); then one game view with a player selector for the
   per-player parts (sync options, notifications, run timer), while the player list/map show everyone already. The
   most compact for running several consoles, and the most UI work: the alttp view has to be split into per-player
   and shared parts.
4. **Side-by-side columns.** Today's page squeezed into one column per player. Everything visible, but the alttp game
   view (map, notification history, debug sections) does not fit in half a window.

### B. What the local players share

1. **ROM and server connection shared, player name/team/color/SNES per player.** Matches co-op: everyone plays the
   same seed in the same group. One ROM upload, one Connect button joins every player.
2. **Only the ROM shared.** Players can be in different groups/servers.
3. **Nothing shared.** Each player is a full copy of today's page; simplest model, most clicking.

Sync options (`syncItems`, ...) follow the game config: per player under 1 and 3 or shared, decided with this choice.

### C. Logging

1. **One log file, `[pN]` prefix** on every line (planned above).
2. **One log file per player** (`o2-<ts>-p2.log`) — needs every `log.Printf` routed through a per-session logger
   before it is useful, and `/log.txt` would have to zip or pick one.

## Decisions (2026-11-28)

- **A. UI layout:** 1, tabs per player + summary strip of every player's GO lights.
- **B. Sharing:** 1, the ROM and the server connection (host, group, password) are shared; player name, team, color and
  SNES device are per player. Sync options are shared too, since they describe how the group plays; the player color
  stays per player. Under `config.json` v2 that puts `rom`, `server` (minus name/team) and the game's sync options in
  `shared`, and `snes`, `playerName`, `team` and `playerColor` in each session.
- **C. Logging:** 1, one log file with a `[pN]` prefix on each line.

## Decisions (2026-11-30)

- **Server connection per player** (replaces part of B): each player has their own host, group and password and their
  own Connect/Disconnect; connecting one player no longer connects the others. A new player starts with player 1's
  host, group and password and doesn't connect until told to. In `config.json` each session's `server` holds all five
  fields; `shared.server` is still written from player 1 for an older o2, and a session saved without a host (by the
  o2 of 2026-11-28) takes it from `shared.server` on load.
- **Debug mode shared:** one switch on the /debug page for every player. The root holds it (root view `debug`, command
  `setField {debugMode}`), saves it as `shared.debugMode` and passes it to each game with `Notify("debugMode", on)`;
  the alttp game's own `setField` no longer takes `debugMode`. A configuration without `shared.debugMode` takes player
  1's game setting.

## Status (2026-11-28)

Phases 1–5 are implemented:

- `engine.Root` (`engine/root.go`) holds the device detector (`engine/devices.go`), the shared ROM and server
  settings, the config and the sessions; `engine.Session` (`engine/session.go`) is the old `ViewModel` for one player.
- Players are addressed by **view name** instead of a `"p"` field on commands: a session's views are `p/<id>/<view>`
  both ways, and a name without the prefix (`snes`, `game`, ...) is player 1's. The websocket protocol is unchanged.
  The HTTP endpoints take `?p=<id>`.
- Root views: `o2`, `sessions` (commands `add`, `remove {id}`).
- `config.json` version 2 (`engine/config.go`), with the version 1 fields still written from player 1 so an older o2
  keeps working with it.
- Each player connects to the server on their own, with their own host, group, password, name and team (since
  2026-11-30; before, Connect/Disconnect acted on every player and host/group/password were shared). Debug mode is
  shared (root view `debug`).
- Spectating (the `spectate` branch) is per player: the spectator setting is in each player's server settings, and
  `/ws/spectate/{view}` takes `?p=<id>` like the other endpoints.
- `Root.UpdateAndNotifyView` holds a lock: commands and the SNES/server disconnect callbacks ran the view models'
  `Update` at the same time (a race in single-player too, found by the per-player connect test).
- Devices: one detector for everyone, which stops detecting only once every player is connected; a device held by
  one player is listed as "(player N)" and disabled for the others, and the engine refuses to open it twice.
- Web UI: player tabs, a summary strip of every player's GO lights when there are several, ✕ then "Remove?" on a tab.
  The debug page takes `?p=<id>` and shows a player switcher.
- Logging: `[pN]` prefix on the engine's and the alttp game's lines (`games.LoggerUser`, `Game.log`); the patcher and a
  few helper types without a game pointer still log untagged.
- `games/alttp`: the game's `running` flag is now atomic; it raced between `Stop` and the run loop (single player too).
  `TestTwoGamesRunConcurrently` runs two games at once under `-race` and finds nothing else shared.

Not done yet:

- **Sync options are still per player.** A new player copies player 1's game settings when added, but changing a sync
  checkbox in one tab doesn't change the other. Sharing them needs the game to split its config into shared and
  per-player parts.
