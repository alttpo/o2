// The underworld map's rooms and the overworld's areas as the backend draws them, and picking a point of a room or an
// area to warp Link to in debug mode.
//
// The backend draws the rooms of the loaded ROM one by one (see underworldmap/stream.go), and the overworld's areas
// (underworldmap/overworldstream.go), and tells which ones are ready over server-sent events (/rom/underworld/events,
// /rom/overworld/events); the underworld map shows each room as soon as it is. Hovering a room or an area shows a
// zoomed-in view of it under the cursor, with the rooms or areas around it. In debug mode the view also shows where
// Link would be placed: the nearest point where he can stand that is reachable from its ways in (or any point where he
// can stand, if it has none), from its walk cells (/rom/underworld/walk.json, /rom/overworld/walk.json; see
// underworldmap/walk.go and overworldwalk.go). Clicking pins that point as the target of the Warp section's "Warp to
// map point", and double-clicking warps Link there right away.
import {useEffect, useRef, useState} from "preact/hooks";
import {placeNames} from "./roomnames";
import {SpriteImage, SpriteStore, useStoreVersion} from "./mapsprites";

// the walk cell flags (underworldmap.Walk*):
const WalkStandable = 1 << 0;
const WalkReachable = 1 << 1;
const WalkPassable = 1 << 2;
const WalkHazard = 1 << 3;
const WalkLower = 1 << 4;

export const roomPixels = 512;

// Place is a room of the underworld or an area of the overworld (a parent area: a small one or the top left screen of
// a large one).
export interface Place {
    kind: "room" | "area";
    id: number;
}

// WarpTarget is a point of an underworld room or an overworld area where Link can be placed.
export type WarpTarget = RoomTarget | AreaTarget;

// RoomTarget is a point of an underworld room: Link's coordinates in the room's pixels, as the game keeps them ($22,
// $20), and the layer ($EE).
export interface RoomTarget {
    kind: "room";
    room: number;
    x: number;
    y: number;
    layer: number;
    // whether the point is reachable from the room's ways in:
    reachable: boolean;
    // whether Link is on the lower level there ($0476), which isn't always the layer:
    lower: boolean;
    // the dungeon ($040C) the room is in, $FF for caves and houses:
    palace: number;
}

// AreaTarget is a point of an overworld area: Link's coordinates in the area's pixels (the overworld's, less the
// area's origin).
export interface AreaTarget {
    kind: "area";
    area: number;
    x: number;
    y: number;
    reachable: boolean;
}

export function targetPlace(t: WarpTarget): Place {
    return t.kind === "room" ? {kind: "room", id: t.room} : {kind: "area", id: t.area};
}

// warpOp is the debug op that warps Link to the target.
export function warpOp(t: WarpTarget) {
    if (t.kind === "area") return {t: "warp", w: "area", r: t.area, x: t.x, y: t.y} as const;
    return {t: "warp", w: "room", r: t.room, x: t.x, y: t.y, l: t.layer} as const;
}

// the size of a small overworld area in pixels; a large one is twice as wide and tall:
export const areaPixels = 512;

// which screens of the overworld are part of a large area, which is 2x2 screens as one; from the table
// OverworldScreenSizeFlag in bank $02. The light world and the dark world are laid out the same:
export const owLarge = [
    1, 1, 0, 1, 1, 1, 1, 0,
    1, 1, 0, 1, 1, 1, 1, 0,
    0, 0, 0, 0, 0, 0, 0, 0,
    1, 1, 0, 1, 1, 0, 1, 1,
    1, 1, 0, 1, 1, 0, 1, 1,
    0, 0, 0, 0, 0, 0, 0, 0,
    1, 1, 0, 0, 0, 1, 1, 0,
    1, 1, 0, 0, 0, 1, 1, 0,
];

// owBlock is the same for all the screens of one area: a small area is its own screen and a large area is its top
// left screen; large areas are in pairs of rows 0-1, 3-4 and 6-7 and in pairs of columns within each run of columns:
export function owBlock(r: number, c: number): number {
    if (owLarge[r * 8 + c] === 0) return r * 8 + c;
    const top = Math.floor(r / 3) * 3;
    let start = c;
    while (start > 0 && owLarge[r * 8 + start - 1] !== 0) start--;
    const left = start + ((c - start) & ~1);
    return top * 8 + left;
}

// the underworld map's rooms are 16 to a row, each roomPixels square:
const roomsPerRow = 16;

// placeOrigin is where a room starts on the underworld map, or an area (its top left screen) in the overworld, in
// pixels.
export function placeOrigin(p: Place): [number, number] {
    if (p.kind === "room") return [(p.id % roomsPerRow) * roomPixels, Math.floor(p.id / roomsPerRow) * roomPixels];
    return [(p.id & 7) * areaPixels, ((p.id >> 3) & 7) * areaPixels];
}

// placesAround returns the drawn rooms or areas of place's map that the square of side span at (x, y) (in the map's
// pixels, as placeOrigin's) covers, with where each starts.
export function placesAround(place: Place, x: number, y: number, span: number, drawn: (id: number) => boolean):
    { place: Place, x: number, y: number }[] {
    const out: { place: Place, x: number, y: number }[] = [];
    const seen = new Set<number>();
    const cell = place.kind === "room" ? roomPixels : areaPixels;
    for (let r = Math.floor(y / cell); r * cell < y + span; r++) {
        for (let c = Math.floor(x / cell); c * cell < x + span; c++) {
            let id: number;
            if (place.kind === "room") {
                if (r < 0 || c < 0 || c >= roomsPerRow) continue;
                id = r * roomsPerRow + c;
            } else {
                if (r < 0 || c < 0 || r > 7 || c > 7) continue;
                // the area of the screen, in the place's world:
                id = owBlock(r, c) | (place.id & 0x40);
            }
            if (seen.has(id) || !(id === place.id || drawn(id))) continue;
            seen.add(id);
            const p: Place = {kind: place.kind, id};
            const [ox, oy] = placeOrigin(p);
            out.push({place: p, x: ox, y: oy});
        }
    }
    return out;
}

export interface MapStream {
    // the map's id, for the URLs of its rooms or areas; 0 until the backend has said:
    id: number;
    // the rooms or areas drawn:
    items: Set<number>;
    done: boolean;
    error: string;
}

// useUnderworldStream follows the drawing of the underworld map of the ROM `romKey` names ("" for none).
export function useUnderworldStream(romKey: string): MapStream {
    return useMapStream("underworld", "room", romKey);
}

// useOverworldStream follows the drawing of the overworld's areas of the ROM `romKey` names ("" for none).
export function useOverworldStream(romKey: string): MapStream {
    return useMapStream("overworld", "area", romKey);
}

function useMapStream(map: string, item: string, romKey: string): MapStream {
    const [state, setState] = useState<MapStream>({id: 0, items: new Set(), done: false, error: ""});
    useEffect(() => {
        setState({id: 0, items: new Set(), done: false, error: ""});
        if (!romKey) return;

        const es = new EventSource(`/rom/${map}/events?r=${romKey}`);
        // rooms arrive many at a time; render them in batches:
        let pending: number[] = [];
        let timer = 0;
        const flush = () => {
            timer = 0;
            const add = pending;
            pending = [];
            setState(s => {
                const items = new Set(s.items);
                add.forEach(r => items.add(r));
                return {...s, items};
            });
        };
        es.addEventListener("map", (e: MessageEvent) => {
            const id = parseInt(e.data, 10);
            setState(s => s.id === id ? s : {id, items: new Set(), done: false, error: ""});
        });
        es.addEventListener(item, (e: MessageEvent) => {
            pending.push(parseInt(e.data, 10));
            if (!timer) timer = window.setTimeout(flush, 100);
        });
        es.addEventListener("done", () => {
            es.close();
            flush();
            setState(s => ({...s, done: true}));
        });
        es.addEventListener("failed", (e: MessageEvent) => {
            es.close();
            flush();
            setState(s => ({...s, done: true, error: e.data || "the map could not be drawn from this ROM"}));
        });
        return () => {
            es.close();
            if (timer) window.clearTimeout(timer);
        };
    }, [romKey, map, item]);
    return state;
}

export function roomImageURL(id: number, room: number, full: boolean): string {
    return `/rom/underworld/room.png?id=${id}&room=${room}` + (full ? "&full=1" : "");
}

// areaThumbURL is the image of an overworld area at a quarter of its size, for the overworld map drawn from its areas:
export function areaThumbURL(id: number, area: number): string {
    return `/rom/overworld/area.png?id=${id}&area=${area}&thumb=1`;
}

function placeImageURL(id: number, p: Place): string {
    return p.kind === "room" ? roomImageURL(id, p.id, true) : `/rom/overworld/area.png?id=${id}&area=${p.id}`;
}

function placeWalkURL(id: number, p: Place): string {
    return p.kind === "room" ? `/rom/underworld/walk.json?id=${id}&room=${p.id}`
        : `/rom/overworld/walk.json?id=${id}&area=${p.id}`;
}

// PlaceWalk is where Link can be in a room or an area.
interface PlaceWalk {
    // the dungeon ($040C) the room is in, $FF for caves and houses and the overworld:
    palace: number;
    // the layers Link can be on: bit 0 BG1, bit 1 BG2 (an area has BG1 only):
    layers: number;
    // the number of cells of a side of a layer:
    side: number;
    // the cells of BG1 then BG2:
    cells: Uint8Array;
}

// the walks and full-size images loaded, by map id and place:
const walks = new Map<string, Promise<PlaceWalk | null>>();
const images = new Map<string, HTMLImageElement>();

function placeKey(id: number, p: Place): string {
    return id + ":" + p.kind + ":" + p.id;
}

function loadWalk(id: number, place: Place): Promise<PlaceWalk | null> {
    const key = placeKey(id, place);
    let p = walks.get(key);
    if (!p) {
        p = fetch(placeWalkURL(id, place))
            .then(r => r.ok ? r.json() : null)
            .then(j => {
                if (!j) return null;
                const bin = atob(j.cells);
                const cells = new Uint8Array(bin.length);
                for (let i = 0; i < bin.length; i++) cells[i] = bin.charCodeAt(i);
                if (place.kind === "area") return {palace: 0xFF, layers: 1, side: j.size / 8, cells};
                return {palace: j.palace ?? 0xFF, layers: j.layers, side: 64, cells};
            })
            .catch(() => null);
        walks.set(key, p);
        p.then(w => {
            if (!w) walks.delete(key);
        });
    }
    return p;
}

function loadImage(id: number, place: Place, onLoad: () => void): HTMLImageElement {
    const key = placeKey(id, place);
    let img = images.get(key);
    if (!img) {
        img = new Image();
        img.src = placeImageURL(id, place);
        images.set(key, img);
    }
    if (!img.complete) img.addEventListener("load", onLoad, {once: true});
    return img;
}

// how much farther (in pixels) a reachable point may be than the nearest point where Link can stand, to be preferred:
const preferReachable = 24;

// snap finds where Link is placed for the cursor at px, py of the room or area: the point whose feet's center (x + 8,
// y + 16) is nearest among the points where he can stand, unless a reachable one is barely farther. A point the
// flood fill didn't reach may still be reachable in ways it doesn't know.
export function snap(place: Place, walk: PlaceWalk, px: number, py: number): WarpTarget | null {
    let reach: WarpTarget | null = null, stand: WarpTarget | null = null;
    let reachD = Infinity, standD = Infinity;
    const n = walk.side;
    // a large area has 16384 cells: only those within half a screen of the cursor:
    const reach8 = n > 64 ? 16 : n;
    const r0 = Math.max(0, Math.floor(py / 8) - reach8), r1 = Math.min(n, Math.floor(py / 8) + reach8 + 2);
    const c0 = Math.max(0, Math.floor(px / 8) - reach8), c1 = Math.min(n, Math.floor(px / 8) + reach8 + 2);
    for (let l = 0; l < 2; l++) {
        if ((walk.layers & (1 << l)) === 0) continue;
        for (let row = r0; row < r1; row++) for (let col = c0; col < c1; col++) {
            const f = walk.cells[l * n * n + row * n + col];
            if ((f & WalkStandable) === 0) continue;
            const x = col * 8;
            const y = row * 8 - 8;
            const dx = x + 8 - px;
            const dy = y + 16 - py;
            const d = Math.sqrt(dx * dx + dy * dy);
            const reachable = (f & WalkReachable) !== 0;
            const t: WarpTarget = place.kind === "area"
                ? {kind: "area", area: place.id, x, y, reachable}
                : {
                    kind: "room", room: place.id, x, y, layer: l, reachable, lower: (f & WalkLower) !== 0,
                    palace: walk.palace,
                };
            if (d < standD) {
                standD = d;
                stand = t;
            }
            if (t.reachable && d < reachD) {
                reachD = d;
                reach = t;
            }
        }
    }
    if (reach && reachD <= standD + preferReachable) return reach;
    return stand;
}

export function hex(value: number, digits: number): string {
    return value.toString(16).toUpperCase().padStart(digits, "0");
}

// placeText is the dungeon, number and name of a room, e.g. "Eastern Palace $0C9 Entrance":
export function placeText(room: number, palace: number | undefined): string {
    const {dungeon, name} = placeNames(room, palace);
    return (dungeon ? dungeon + " " : "") + "$" + hex(room, 3) + (name ? " " + name : "");
}

// areaText is the world and number of an area, e.g. "Light World $1B":
export function areaText(area: number): string {
    return (area & 0x40 ? "Dark World" : "Light World") + " $" + hex(area, 2);
}

export function targetText(t: WarpTarget): string {
    if (t.kind === "area") {
        return `${areaText(t.area)} at ($${hex(t.x, 3)}, $${hex(t.y, 3)})` + (t.reachable ? "" : ", maybe cut off");
    }
    return `${placeText(t.room, t.palace)} at ($${hex(t.x, 3)}, $${hex(t.y, 3)}) on ${layerText(t)}` +
        (t.reachable ? "" : ", maybe cut off");
}

// layerText is the layer whose collision Link has, and the level he is on where it isn't the layer's:
function layerText(t: WarpTarget): string {
    if (t.kind === "area") return "";
    return (t.layer ? "BG2" : "BG1") + (t.lower !== !!t.layer ? (t.lower ? " lower" : " upper") : "");
}

// the zoomed-in view: lensSize CSS pixels showing lensSize / lensZoom pixels of the room:
const lensSize = 224;
const lensZoom = 2;

export interface LensProps {
    mapId: number;
    place: Place;
    // whether a room or area of the map is drawn, for the ones around place:
    drawn: (id: number) => boolean;
    // debug mode: where Link would be placed is shown and picked:
    debug: boolean;
    // the cursor in the room's or area's pixels:
    px: number;
    py: number;
    // where the lens goes in its container, in CSS pixels, and whether it goes left or above of that point:
    left: number;
    top: number;
    flipX: boolean;
    flipY: boolean;
    // called with where Link would be placed (null if nowhere or not known yet):
    onSnap: (t: WarpTarget | null) => void;
    // the players on the map, where they are in the game's pixels (wx, wy: from room $000's top left in the
    // underworld, the world's top left on the overworld), whose sprites the store has, drawn at the lens's scale:
    players?: { p: { name: string }, wx: number, wy: number }[];
    sprites?: SpriteStore;
    // where a player's sprite image is anchored, in the game's pixels (by default, where the player is):
    spriteAt?: (q: { p: { name: string }, wx: number, wy: number }, img: SpriteImage) => [number, number];
}

const noSprites = new SpriteStore();

export function WarpLens(p: LensProps) {
    const canvas = useRef<HTMLCanvasElement>(null);
    const [loaded, setLoaded] = useState(0);
    const sprites = p.sprites ?? noSprites;
    const spritesVersion = useStoreVersion(sprites);
    const playersKey = (p.players ?? []).map(q => `${q.p.name}@${q.wx},${q.wy}`).join(";");

    const {kind, id} = p.place;
    const [walk, setWalk] = useState<PlaceWalk | null | undefined>(undefined);
    useEffect(() => {
        let live = true;
        setWalk(undefined);
        if (!p.debug) return;
        loadWalk(p.mapId, p.place).then(w => {
            if (live) setWalk(w);
        });
        return () => {
            live = false;
        };
    }, [p.mapId, kind, id, p.debug]);

    const target = p.debug && walk ? snap(p.place, walk, p.px, p.py) : null;
    const targetLayer = target?.kind === "room" ? target.layer : 0;
    useEffect(() => p.onSnap(target), [target?.x, target?.y, targetLayer, kind, id, walk]);

    useEffect(() => {
        const c = canvas.current;
        if (!c) return;
        const ctx = c.getContext("2d");
        if (!ctx) return;
        const span = lensSize / lensZoom;
        const x0 = Math.round(p.px - span / 2);
        const y0 = Math.round(p.py - span / 2);

        ctx.imageSmoothingEnabled = false;
        ctx.fillStyle = "black";
        ctx.fillRect(0, 0, lensSize, lensSize);
        // the place and the rooms or areas around it, each where it is on the map:
        const [ox, oy] = placeOrigin(p.place);
        for (const n of placesAround(p.place, ox + x0, oy + y0, span, p.drawn)) {
            const img = loadImage(p.mapId, n.place, () => setLoaded(k => k + 1));
            if (!img.complete || !img.naturalWidth) continue;
            // the part of the image in the lens:
            const sx = Math.max(0, ox + x0 - n.x), sy = Math.max(0, oy + y0 - n.y);
            const ex = Math.min(img.naturalWidth, ox + x0 + span - n.x), ey = Math.min(img.naturalHeight, oy + y0 + span - n.y);
            if (ex <= sx || ey <= sy) continue;
            ctx.drawImage(img, sx, sy, ex - sx, ey - sy,
                (n.x + sx - ox - x0) * lensZoom, (n.y + sy - oy - y0) * lensZoom, (ex - sx) * lensZoom, (ey - sy) * lensZoom);
        }

        // the players, at full scale:
        for (const q of p.players ?? []) {
            const img = sprites.images.get(q.p.name);
            if (!img?.canvas) continue;
            const [wx, wy] = p.spriteAt ? p.spriteAt(q, img) : [q.wx, q.wy];
            const sx = (wx + img.dx - ox - x0) * lensZoom, sy = (wy + img.dy - oy - y0) * lensZoom;
            if (sx >= lensSize || sy >= lensSize || sx + img.w * lensZoom <= 0 || sy + img.h * lensZoom <= 0) continue;
            ctx.drawImage(img.canvas, sx, sy, img.w * lensZoom, img.h * lensZoom);
        }

        // where Link would be: his 16x24 body:
        if (target) {
            const lx = (target.x - x0) * lensZoom;
            const ly = (target.y - y0) * lensZoom;
            ctx.strokeStyle = target.reachable ? "rgb(0, 255, 0)" : "rgb(255, 200, 0)";
            ctx.lineWidth = 1;
            ctx.strokeRect(lx + 0.5, ly + 0.5, 16 * lensZoom - 1, 24 * lensZoom - 1);
        }

        // the cursor:
        const cx = lensSize / 2 + 0.5;
        ctx.strokeStyle = "white";
        ctx.beginPath();
        ctx.moveTo(cx - 8, cx);
        ctx.lineTo(cx + 8, cx);
        ctx.moveTo(cx, cx - 8);
        ctx.lineTo(cx, cx + 8);
        ctx.stroke();
    }, [p.mapId, kind, id, p.px, p.py, walk, loaded, target?.x, target?.y, targetLayer, spritesVersion, playersKey]);

    const caption = !p.debug ? ""
        : walk === undefined ? "loading…"
        : walk === null ? "can't warp here"
            : target ? `→ ($${hex(target.x, 3)}, $${hex(target.y, 3)})` + (target.kind === "room" ? " " + layerText(target) : "") +
                (target.reachable ? "" : " (maybe cut off)")
                : "no place to stand";
    const style = `left: ${p.left}px; top: ${p.top}px; transform: translate(${p.flipX ? "calc(-100% - 16px)" : "16px"}, ` +
        `${p.flipY ? "calc(-100% - 16px)" : "16px"})`;
    return <div class="warp-lens" style={style}>
        <div class="warp-lens-caption warp-lens-place">
            {kind === "room" ? placeText(id, walk ? walk.palace : undefined) : areaText(id)}
        </div>
        <canvas ref={canvas} width={lensSize} height={lensSize}/>
        <div class="warp-lens-caption mono">
            (${hex(Math.floor(p.px), 3)}, ${hex(Math.floor(p.py), 3)}) {caption}
        </div>
    </div>;
}
