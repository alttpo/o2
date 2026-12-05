import {useEffect, useRef, useState} from "preact/hooks";
import {Fragment} from "preact";
import {ViewModel} from "../../viewmodel";
import {sessionViewModel} from "../../connection";

// The Spectate views (see games/alttp/spectate): a 4x2 grid of the group's players in index order, left to right and
// top to bottom, starting from the player the offset picks. Each view is a tile with its canvas, showing the player's
// screen as they see it. A view's
// frames come over a websocket of its own, /ws/spectate/{id}?p=<player>, which a Web Worker reads and draws into the canvas
// (transferControlToOffscreen), so that 8 views at 60 frames a second never run on the page's main thread. The views
// are one section of the page, below the selected player's tab, served by one local player's game (SpectateSection):
// a view's socket is open once, rather than once per player tab, where a second socket for the same view was refused
// and the views stayed black.

// the views, as the server can put a client in 8 sectors:
const maxViews = 8;
const gridCols = 4;
// localStorage keys of the first player shown and of the views' aspect ratio:
const offsetKey = "o2.spectate.offset";
const aspectKey = "o2.spectate.aspect";
const scaleKey = "o2.spectate.scale";

// the views' scales: a whole multiple of the SNES's 224 lines (and of its 256 pixels at 8:7); 0 fits the views to
// the page's width, in whole multiples where they fit:
const viewScales = [0, 1, 2, 3, 4, 5, 6];

function loadScale(): number {
    const n = parseInt(localStorage.getItem(scaleKey) || "0", 10);
    return viewScales.includes(n) ? n : 0;
}

// The views' aspect ratio: "8:7" shows the SNES's 256x224 pixels square, as emulators do by default; "4:3" stretches
// them to a TV's shape, as the SNES drew them on one (each pixel 8:7 wide).
type Aspect = "8:7" | "4:3";

function loadAspect(): Aspect {
    return localStorage.getItem(aspectKey) === "4:3" ? "4:3" : "8:7";
}

// the width of a frame shown 224 pixels high, and the CSS aspect ratio, by aspect:
const aspectWidth: Record<Aspect, number> = {"8:7": 256, "4:3": 224 * 4 / 3};
const aspectCSS: Record<Aspect, string> = {"8:7": "256 / 224", "4:3": "4 / 3"};

// frame statuses, the same as spectate's view.go:
const statusOK = 0, statusLoading = 1, statusNotInGame = 2, statusNoPlayer = 3, statusNeedsMultiSector = 4,
    statusError = 5, statusTooManyPlaces = 6, statusTitleCard = 7, statusStale = 0x80;

// each view's colour, by its id, for its tile and its player's dot on the map:
export const viewColors = ["", "#e6194b", "#3cb44b", "#ffe119", "#4363d8", "#f58231", "#911eb4", "#46f0f0", "#f032e6"];

export type ViewState = {
    id: number;
    player: string;
};

function loadOffset(): number {
    const n = parseInt(localStorage.getItem(offsetKey) || "0", 10);
    return isFinite(n) && n >= 0 ? n : 0;
}

// the worker's source: it connects to the view's socket (reconnecting with backoff, and sending the view's player
// again), draws every frame into the canvas, and tells the page the frame's status when it changes.
const workerSource = `
let ctx = null, img = null, ws = null, url = null, ctl = {}, backoff = 250, closed = false;
let last = {status: -1, n: -1, module: -1, connected: false};
function tell(m) {
    let changed = false;
    for (const k in m) { if (last[k] !== m[k]) { changed = true; last[k] = m[k]; } }
    if (changed) postMessage(Object.assign({}, last));
}
function connect() {
    if (closed) return;
    ws = new WebSocket(url);
    ws.binaryType = "arraybuffer";
    ws.onopen = () => { backoff = 250; ws.send(JSON.stringify(ctl)); tell({connected: true}); };
    ws.onmessage = (e) => {
        if (!(e.data instanceof ArrayBuffer) || e.data.byteLength < 8 + 256 * 224 * 4) return;
        const dv = new DataView(e.data);
        const status = dv.getUint8(4), n = dv.getUint16(5, true), module = dv.getUint8(7);
        if (ctx) {
            img.data.set(new Uint8ClampedArray(e.data, 8, 256 * 224 * 4));
            ctx.putImageData(img, 0, 0);
        }
        tell({status, n, module});
    };
    ws.onclose = () => {
        tell({connected: false});
        if (closed) return;
        setTimeout(connect, backoff);
        backoff = Math.min(backoff * 2, 5000);
    };
}
onmessage = (e) => {
    const m = e.data;
    if (m.canvas) { ctx = m.canvas.getContext("2d"); img = ctx.createImageData(256, 224); }
    if (m.control) {
        Object.assign(ctl, m.control);
        if (ws && ws.readyState === 1) ws.send(JSON.stringify(m.control));
    }
    if (m.url) { url = m.url; connect(); }
    if (m.close) { closed = true; if (ws) ws.close(); close(); }
};
`;

let workerURL: string | null = null;

function newViewWorker(): Worker {
    if (!workerURL) {
        workerURL = URL.createObjectURL(new Blob([workerSource], {type: "text/javascript"}));
    }
    return new Worker(workerURL);
}

type FrameInfo = {
    status: number;
    n: number;
    module: number;
    connected: boolean;
};

type SpectateViewProps = {
    // the local player watching, whose game serves the view; "" for the first:
    session: string;
    view: ViewState;
    // the player, from the players list:
    p: any;
    aspect: Aspect;
    // the scale picked, 0 to fit:
    scale: number;
    expanded: boolean;
    hidden: boolean;
    onExpand: () => void;
};

// useCanvasWidth returns the width of a tile's canvas: the scale picked, or a whole multiple of the frame's width at
// the aspect ratio when the tile fits one, so that every line is a whole number of screen lines high (and at 8:7,
// pixels stay square and sharp).
function useCanvasWidth(tileRef: { current: HTMLDivElement | null }, aspect: Aspect, scale: number): string {
    const [canvasWidth, setCanvasWidth] = useState("100%");
    useEffect(() => {
        const fw = aspectWidth[aspect];
        if (scale > 0) {
            setCanvasWidth(`${scale * fw}px`);
            return;
        }
        const tile = tileRef.current;
        if (!tile || typeof ResizeObserver === "undefined") {
            return;
        }
        const fit = () => {
            const w = tile.clientWidth - 8;
            setCanvasWidth(w >= fw ? `${Math.floor(Math.floor(w / fw) * fw)}px` : "100%");
        };
        const ro = new ResizeObserver(fit);
        ro.observe(tile);
        fit();
        return () => ro.disconnect();
    }, [aspect, scale]);
    return canvasWidth;
}

// a tile's frame: its border, its header row, the picture and its caption row. A view and an empty place in the grid
// are both drawn in one, so that they're the same size.
function tileStyle(id: number, hidden: boolean, empty: boolean): string {
    return `display: ${hidden ? "none" : "flex"}; flex-direction: column; min-width: 0; ` +
        `border: 2px ${empty ? "dashed" : "solid"} ${viewColors[id]}; padding: 0.25em`;
}

function pictureStyle(canvasWidth: string, aspect: Aspect): string {
    return `width: ${canvasWidth}; align-self: center; aspect-ratio: ${aspectCSS[aspect]}; image-rendering: pixelated; ` +
        `background: #000; margin-top: 0.25em`;
}

const headerStyle = "display: flex; gap: 0.25em; align-items: center";
const captionStyle = "display: flex; gap: 0.5em; font-size: 0.85em; min-height: 1.3em";

// EmptyView is a place in the grid without a player, the size of a view, without a socket.
function EmptyView({id, aspect, scale, hidden}: { id: number, aspect: Aspect, scale: number, hidden: boolean }) {
    const tileRef = useRef<HTMLDivElement>(null);
    const canvasWidth = useCanvasWidth(tileRef, aspect, scale);
    return <div class="spectate-view" ref={tileRef} style={tileStyle(id, hidden, true) + "; opacity: 0.4"}>
        <div style={headerStyle}>
            <span style="flex: 1">&nbsp;</span>
            {/* the expand button's place, so that the header is as high as a view's: */}
            <button type="button" style="visibility: hidden" tabIndex={-1}>⤢</button>
        </div>
        <div style={pictureStyle(canvasWidth, aspect) + "; display: flex; align-items: center; justify-content: center"}>
            no player
        </div>
        <div style={captionStyle}/>
    </div>;
}

// the title card shown for a module the views don't draw (the intro, the attract mode, the credits and the like), by
// module:
const titleCards: Record<number, string> = {
    0x00: "INTRO", 0x01: "File select", 0x02: "Copying a file", 0x03: "Erasing a file", 0x04: "Naming a file",
    0x05: "Loading the game", 0x06: "Entering the dungeon", 0x14: "ATTRACT",
    0x17: "Save and quit", 0x18: "Ganon emerges", 0x19: "Triforce room", 0x1A: "Credits", 0x1B: "Choosing where to start",
};

function SpectateView({session, view, p, aspect, scale, expanded, hidden, onExpand}: SpectateViewProps) {
    const canvasRef = useRef<HTMLCanvasElement>(null);
    const tileRef = useRef<HTMLDivElement>(null);
    const workerRef = useRef<Worker | null>(null);
    const [info, setInfo] = useState<FrameInfo>({status: -1, n: 0, module: 0, connected: false});
    const canvasWidth = useCanvasWidth(tileRef, aspect, scale);

    // one worker and socket for the life of the tile:
    useEffect(() => {
        const canvas = canvasRef.current as any;
        if (!canvas || !canvas.transferControlToOffscreen) {
            return;
        }
        const w = newViewWorker();
        workerRef.current = w;
        w.onmessage = (e: MessageEvent) => setInfo(e.data as FrameInfo);
        const off = canvas.transferControlToOffscreen();
        w.postMessage({canvas: off}, [off]);
        w.postMessage({control: {player: view.player}});
        const proto = location.protocol === "https:" ? "wss:" : "ws:";
        // the views of the local player whose page this is:
        const q = session ? `?p=${encodeURIComponent(session)}` : "";
        w.postMessage({url: `${proto}//${location.host}/ws/spectate/${view.id}${q}`});
        return () => {
            w.postMessage({close: true});
            workerRef.current = null;
        };
    }, [view.id, session]);

    // the player follows the grid:
    useEffect(() => {
        workerRef.current?.postMessage({control: {player: view.player}});
    }, [view.player]);

    const status = info.status & ~statusStale;
    const where = p ? (((p.location & 0x10000) != 0) ? p.underworld : p.overworld) : "";
    let badge = "";
    if (!info.connected) {
        badge = "connecting…";
    } else if (status === statusLoading) {
        badge = "loading…";
    } else if (status === statusNotInGame) {
        badge = "not in a game";
    } else if (status === statusTitleCard) {
        badge = "";
    } else if (status === statusNoPlayer) {
        badge = view.player ? `${view.player} left` : "pick a player";
    } else if (status === statusNeedsMultiSector) {
        badge = "this server can't show more than one location at a time";
    } else if (status === statusTooManyPlaces) {
        badge = "the other views' players are in as many places as the server allows";
    } else if (status === statusError) {
        badge = "couldn't load this place";
    } else if (status === statusOK && (info.status & statusStale) != 0) {
        badge = "stale";
    }

    // a module the views don't draw shows its title card over the picture:
    const card = info.connected && status === statusTitleCard
        ? (titleCards[info.module] ?? `Module $${("0" + info.module.toString(16).toUpperCase()).slice(-2)}`)
        : "";

    return <div class="spectate-view" ref={tileRef} style={tileStyle(view.id, hidden, false)}>
        <div style={headerStyle}>
            <span class="mono" title="Player index">{p && p.index >= 0 ? ("00" + p.index.toString(16).toUpperCase()).slice(-3) : ""}</span>
            <span style="flex: 1; min-width: 0; overflow: hidden; text-overflow: ellipsis; white-space: nowrap"
                  title={p?.local ? "A local player of this o2, drawn from what it sends the others" : "The player this view shows"}>
                {view.player}{p?.local ? " (local)" : ""}</span>
            <button type="button" title={expanded ? "Show all views" : "Show this view alone"}
                    onClick={onExpand}>{expanded ? "⤡" : "⤢"}</button>
        </div>
        <div style={`position: relative; align-self: center; width: ${canvasWidth}`}>
            <canvas ref={canvasRef} width={256} height={224} style={pictureStyle("100%", aspect)}/>
            {card && <div class="spectate-title-card"
                          style="position: absolute; inset: 0.25em 0 0 0; display: flex; align-items: center; justify-content: center; text-align: center; color: #ddd; font-size: 1.3em; letter-spacing: 0.05em; pointer-events: none">
                {card}</div>}
        </div>
        <div style={captionStyle}>
            <span style="flex: 1; overflow: hidden; text-overflow: ellipsis; white-space: nowrap">{where}</span>
            {info.connected && status !== statusNoPlayer ? <span class="mono" title="Module">
                ${("0" + info.module.toString(16).toUpperCase()).slice(-2)}</span> : null}
            {badge ? <span class="spectate-badge" style="color: #fc6">{badge}</span> : null}
        </div>
    </div>;
}

// the group's players a view can show, in index order: the server hides spectators. Every local player of this o2
// (locals: each local player's view model) with a SNES connected is drawn from what its own game sends, as the
// others' views draw it, and marked local, whether or not it is connected to the server; one the watcher's group
// doesn't list (not connected, not joined yet, or in another group) comes first. A local player without a SNES isn't
// shown, even when the server lists it. The players the players list leaves out as they've sent nothing for a while
// ("game/away": in the file select, say) are in the group all the same, and their views show them:
function watchable(vm: ViewModel, locals: ViewModel[]): any[] {
    const nameOf = (l: ViewModel) => (l.server?.playerName?.trim() || "") as string;
    const localNames = new Set(locals.map(nameOf).filter(n => n));
    const playing = locals.filter(l => l.snes?.isConnected && nameOf(l));
    const playingNames = new Set(playing.map(nameOf));
    const listed = (vm["game/players"] || []) as any[];
    const away = ((vm["game/away"] || []) as any[]).filter((a: any) => !listed.some((p: any) => p.index === a.index));
    const players = [...listed, ...away]
        .filter((p: any) => p.index >= 0 && !p.incompatible && p.name)
        .filter((p: any) => !localNames.has(p.name) || playingNames.has(p.name))
        .sort((a: any, b: any) => a.index - b.index)
        .map((p: any) => localNames.has(p.name) ? {...p, local: true} : p);
    // the local players the group doesn't list, as their own games see them: out of a group (game/self), else
    // themselves in their own players list:
    const selves = playing.map(l => {
        const name = nameOf(l);
        const self = (l["game/self"] as any) ??
            ((l["game/players"] || []) as any[]).find((p: any) => p.name === name);
        return self?.name ? {...self, index: -1, local: true} : {index: -1, local: true, name, location: 0};
    }).filter(self => !players.some((p: any) => p.name === self.name));
    return [...selves, ...players];
}

export function SpectatePage({vm, locals, session, onViews}: {
    vm: ViewModel,
    // every local player's view model, the watching one's too:
    locals: ViewModel[],
    // the local player watching; "" for the first:
    session: string,
    onViews?: (views: ViewState[]) => void
}) {
    const [offset, setOffset] = useState<number>(loadOffset);
    const [aspect, setAspect] = useState<Aspect>(loadAspect);
    const [scale, setScale] = useState<number>(loadScale);
    const [expanded, setExpanded] = useState<number | null>(null);

    const players = watchable(vm, locals);
    // the first player shown, kept within the list:
    const first = Math.max(0, Math.min(offset, players.length - 1));
    const views: ViewState[] = [];
    for (let i = 0; i < maxViews; i++) {
        const p = players[first + i];
        views.push({id: i + 1, player: p ? p.name : ""});
    }
    const key = views.map(v => v.player).join("\n");
    useEffect(() => {
        onViews?.(views.filter(v => v.player));
    }, [key]);
    useEffect(() => localStorage.setItem(offsetKey, String(offset)), [offset]);
    useEffect(() => localStorage.setItem(aspectKey, aspect), [aspect]);
    useEffect(() => localStorage.setItem(scaleKey, String(scale)), [scale]);

    const step = (d: number) => setOffset(Math.max(0, Math.min(first + d, players.length - 1)));
    const shown = views.filter(v => v.player).length;
    // the view shown alone, while it has a player:
    const exp = expanded !== null && views[expanded - 1]?.player ? expanded : null;
    const cols = exp !== null ? 1 : gridCols;

    return <div>
        <div style="display: flex; align-items: center; gap: 0.5em">
            <h5 style="flex: 1">Spectate</h5>
            <label title="8:7 shows the SNES's pixels square, as emulators do. 4:3 stretches them to the TV's shape the game was drawn for.">
                aspect:&nbsp;<select value={aspect}
                                     onChange={e => setAspect((e.currentTarget as HTMLSelectElement).value as Aspect)}>
                    <option value="8:7">8:7 (square pixels)</option>
                    <option value="4:3">4:3</option>
                </select>
            </label>
            <label title="The views' scale: a whole multiple of the SNES's lines (and pixels, at 8:7), or fitted to the page's width. Views at a scale picked wrap onto as many rows as they need.">
                scale:&nbsp;<select value={scale}
                                    onChange={e => setScale(parseInt((e.currentTarget as HTMLSelectElement).value, 10))}>
                    {viewScales.map(n => <option value={n}>{n === 0 ? "fit width" : `${n}x`}</option>)}
                </select>
            </label>
            <span title="The players shown, in player index order">
                {players.length === 0 ? "no players" : `players ${first + 1}–${first + shown} of ${players.length}`}
            </span>
            <button type="button" disabled={first <= 0} title="Start a page of players earlier"
                    onClick={() => step(-maxViews)}>«</button>
            <button type="button" disabled={first <= 0} title="Start one player earlier"
                    onClick={() => step(-1)}>‹</button>
            <label title="The first player shown, by their place in the list of players">
                first:&nbsp;<input type="number" min={1} max={Math.max(1, players.length)} value={first + 1}
                                   style="width: 4em"
                                   onInput={e => {
                                       const n = parseInt((e.currentTarget as HTMLInputElement).value, 10);
                                       if (isFinite(n)) setOffset(Math.max(0, n - 1));
                                   }}/>
            </label>
            <button type="button" disabled={first + 1 >= players.length} title="Start one player later"
                    onClick={() => step(1)}>›</button>
            <button type="button" disabled={first + maxViews >= players.length} title="Start a page of players later"
                    onClick={() => step(maxViews)}>»</button>
        </div>
        <div style={scale > 0
            // at a scale picked, each view is as wide as its picture, and they wrap:
            ? "display: flex; flex-wrap: wrap; gap: 0.5em; justify-content: center"
            : `display: grid; gap: 0.5em; grid-template-columns: repeat(${cols}, minmax(0, 1fr))`}>
            {views.map(v => {
                const hidden = exp !== null && exp !== v.id;
                if (!v.player) {
                    // no player for this place: an empty tile the size of a view, without a socket:
                    return <EmptyView key={v.id} id={v.id} aspect={aspect} scale={scale} hidden={hidden}/>;
                }
                return <SpectateView key={v.id} session={session} view={v} p={players[first + v.id - 1]}
                                     aspect={aspect}
                                     scale={scale}
                                     hidden={hidden}
                                     expanded={exp === v.id}
                                     onExpand={() => setExpanded(exp === v.id ? null : v.id)}/>;
            })}
        </div>
    </div>;
}

// localStorage key of whether the page shows the Spectate views:
const watchOthersKey = "o2.alttp.watchOthers";

// watcherOf picks the local player whose game serves the views: a spectator first, then a player connected to the
// server, then one with its SNES connected, then any, among those with ALTTP loaded; null when none has:
function watcherOf(vm: ViewModel, ids: string[]): { id: string, vm: ViewModel } | null {
    const all = alttpSessions(vm, ids);
    return all.find(w => w.vm.server?.spectator)
        ?? all.find(w => w.vm.server?.isConnected)
        ?? all.find(w => w.vm.snes?.isConnected)
        ?? all[0]
        ?? null;
}

// alttpSessions returns the local players with ALTTP loaded, with their view models:
function alttpSessions(vm: ViewModel, ids: string[]): { id: string, vm: ViewModel }[] {
    return ids.map(id => ({id, vm: sessionViewModel(vm, id)}))
        .filter(w => w.vm.game?.isCreated && w.vm.game?.gameName === "ALTTP");
}

// SpectateSection is the page's Spectate views, below the player tabs: one set of views for the page whichever tab
// is selected, served by the game of the local player watcherOf picks. A spectator always shows them; a player opens
// them with "Watch players". onViews gets the views with a player, for the map to ring their players.
export function SpectateSection({vm, ids, onViews}: {
    vm: ViewModel,
    ids: string[],
    onViews: (views: ViewState[]) => void
}) {
    const [watchOthers, setWatchOthers] = useState(() => localStorage.getItem(watchOthersKey) === "1");
    useEffect(() => localStorage.setItem(watchOthersKey, watchOthers ? "1" : "0"), [watchOthers]);

    const watcher = watcherOf(vm, ids);
    const spectator = !!watcher?.vm.server?.spectator;
    const open = !!watcher && (spectator || watchOthers);
    useEffect(() => {
        if (!open) onViews([]);
    }, [open]);
    if (!watcher) {
        return null;
    }
    const name = watcher.vm.server?.playerName?.trim() || `Player ${watcher.id}`;

    return <div class="content" style="width: 100%; box-sizing: border-box">
        {!spectator && <label for="watchOthers"
                              title="Show the players' screens in a 4x2 grid, this o2's local players too as the others see them. While it's open, o2 also receives the room and sprite updates of the places they're in.">
            <input type="checkbox"
                   id="watchOthers"
                   checked={watchOthers}
                   onChange={e => setWatchOthers((e.target as HTMLInputElement).checked)}
            />Watch players
        </label>}
        {open && ids.length > 1 &&
            <div class="hint" title="The views' rooms and areas are received over this player's server connection">
                watching through {name}
            </div>}
        {/* a different watcher is a different game's views: new sockets for it */}
        {open && <SpectatePage key={watcher.id} vm={watcher.vm} locals={alttpSessions(vm, ids).map(w => w.vm)}
                               session={watcher.id} onViews={onViews}/>}
    </div>;
}
