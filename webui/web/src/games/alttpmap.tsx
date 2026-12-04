// The world map: the light world, dark world or underworld map of the loaded ROM, with lines between its areas or
// rooms, the areas and rooms the players are in outlined, the area and room numbers around it, and each player's
// sprites (see alttp/mapsprites.tsx) at the scale of the map's thumbnails, a quarter of the game's pixels (a dot for a
// player whose sprites o2 hasn't had yet). A port of alttpo's WorldMapWindow. The map is as wide as the page lets it be,
// in a whole multiple of its pixels where it fits, or at a scale picked. The underworld's rooms show up one by one as the backend draws them; the
// light and dark worlds are the game's map image, or with the Areas checkbox their areas drawn the same way. In debug
// mode a point of a room or of an overworld area can be picked to warp Link to, or double-clicked to warp him
// there (see alttp/warpmap.tsx).
import {useEffect, useRef, useState} from "preact/hooks";
import {Fragment} from "preact";
import {ViewModel} from "../viewmodel";
import {SpriteCanvas, SpriteImage, SpriteStore, useSpriteStore, useStoreVersion} from "./alttp/mapsprites";
import {
    areaPixels,
    areaThumbURL,
    owBlock,
    owLarge,
    Place,
    roomImageURL,
    targetPlace,
    useOverworldStream,
    useUnderworldStream,
    WarpLens,
    WarpTarget
} from "./alttp/warpmap";

// a player's position, from the "game/positions" view model:
export interface PlayerPosition {
    index: number;
    name: string;
    color: number;
    local: boolean;
    module: number;
    location: number;
    x: number;
    y: number;
    lastOverworldX: number;
    lastOverworldY: number;
}

const enum Screen {
    LightWorld = 0,
    DarkWorld = 1,
    Underworld = 2,
}

const screenNames = ["Light World", "Dark World", "Underworld"];

// localStorage keys of the map's Auto checkbox, the map picked while it is off, and the Areas checkbox:
const autoKey = "o2.alttp.map.auto";
const screenKey = "o2.alttp.map.screen";
const areasKey = "o2.alttp.map.areas";
const scaleKey = "o2.alttp.map.scale";

// the scales the map can be shown at, in whole multiples of its pixels; 0 fits it to the page's width:
const mapScales = [0, 1, 2, 3, 4, 5, 6, 8];

// the overworld maps are drawn in units of 16 of the overworld's pixels, the map image's pixels.
// the size of an overworld map image in pixels:
const owWidth = 48 * 8;
const owHeight = 57 * 8;
// the map image starts this many pixels into the Mode 7 tilemap:
const owLeft = 8 * 8;
const owTop = 4 * 8;
// added to an overworld coordinate before it is divided by 16 to place it on the map:
const owSprLeft = 2048;
const owSprTop = 2132;
// the overworld drawn from its areas is 8x8 areas of 512 pixels, from the overworld's origin:
const owAreasSize = 8 * areaPixels / 16;

// the underworld map is drawn in the game's own coordinates: 16 columns and 19 rows of rooms of 512x512 pixels, the
// last row holding only rooms $120..$127:
const uwCols = 16;
const uwRows = 19;
const uwRoomCount = 0x128;
const uwRoom = 512;
const uwWidth = uwCols * uwRoom;
const uwHeight = uwRows * uwRoom;
// the lines between areas and rooms are half as bright as the brightest of the maps, and the lines around the
// players' areas and rooms brighter than it (alttpo's mapMaxBrightness of 140); the underworld map image is darkened
// to about as bright as the overworld maps:
const gridColor = "rgb(66, 66, 66)";
const highlightColor = "rgb(247, 247, 247)";
const axisColor = "rgb(140, 140, 140)";
const underworldFilter = "brightness(0.6)";

interface Geometry {
    width: number;
    height: number;
    cols: number;
    rows: number;
    // where the first column and row start and the size of each:
    x0: number;
    y0: number;
    cell: number;
}

// geometryFor is the geometry of the map of the screen; `areas` is the overworld drawn from its areas. On the
// overworld, (x0, y0) is where the overworld's origin is on the map:
function geometryFor(screen: Screen, areas: boolean): Geometry {
    if (screen === Screen.Underworld) {
        return {width: uwWidth, height: uwHeight, cols: uwCols, rows: uwRows, x0: 0, y0: 0, cell: uwRoom};
    }
    if (areas) {
        return {width: owAreasSize, height: owAreasSize, cols: 8, rows: 8, x0: 0, y0: 0, cell: areaPixels / 16};
    }
    return {
        width: owWidth,
        height: owHeight,
        cols: 8,
        rows: 8,
        x0: owSprLeft / 16 - owLeft,
        y0: owSprTop / 16 - owTop,
        cell: 512 / 16,
    };
}

function hex(value: number, digits: number): string {
    return value.toString(16).toUpperCase().padStart(digits, "0");
}

// uwHasRoom tells if there is an underworld room at row r, column c of the map; the last row is half empty:
function uwHasRoom(r: number, c: number): boolean {
    return r >= 0 && c >= 0 && c < uwCols && r * uwCols + c < uwRoomCount;
}

// gridPath is an SVG path of the lines between the rooms or areas; areas within a large area have none:
function gridPath(screen: Screen, g: Geometry): string {
    const d: string[] = [];
    const {cols, rows, x0, y0, cell} = g;

    // lines between columns, in segments of rows:
    for (let c = 0; c <= cols; c++) {
        let segStart = -1;
        for (let r = 0; r <= rows; r++) {
            let draw = false;
            if (r < rows) {
                draw = screen === Screen.Underworld
                    ? uwHasRoom(r, c - 1) || uwHasRoom(r, c)
                    : c === 0 || c === cols || owBlock(r, c - 1) !== owBlock(r, c);
            }
            if (draw && segStart < 0) segStart = r;
            if (!draw && segStart >= 0) {
                d.push(`M${x0 + cell * c} ${y0 + cell * segStart}V${y0 + cell * r}`);
                segStart = -1;
            }
        }
    }

    // lines between rows, in segments of columns:
    for (let r = 0; r <= rows; r++) {
        let segStart = -1;
        for (let c = 0; c <= cols; c++) {
            let draw = false;
            if (c < cols) {
                draw = screen === Screen.Underworld
                    ? uwHasRoom(r - 1, c) || uwHasRoom(r, c)
                    : r === 0 || r === rows || owBlock(r - 1, c) !== owBlock(r, c);
            }
            if (draw && segStart < 0) segStart = c;
            if (!draw && segStart >= 0) {
                d.push(`M${x0 + cell * segStart} ${y0 + cell * r}H${x0 + cell * c}`);
                segStart = -1;
            }
        }
    }

    return d.join("");
}

// inUnderworldMap tells if the player is in a room that is on the underworld map; the rooms of dungeons, caves and
// houses are all below $128, including the rooms from $100 up (e.g. Link's house is room $104):
function inUnderworldMap(p: PlayerPosition): boolean {
    return (p.location & 0x010000) !== 0 && (p.location & 0xFFFF) < uwRoomCount;
}

// inGame tells if the player is in a module of the game itself, and not at the title screen, file select, intro or
// end of the game, where they have no position:
function inGame(p: PlayerPosition): boolean {
    if (p.module <= 0x05) return false;
    if (p.module === 0x14) return false;
    if (p.module >= 0x1B) return false;
    return true;
}

function screenFor(p: PlayerPosition): Screen {
    if (inUnderworldMap(p)) {
        // dungeons, and caves and houses too, which are the rooms of the underworld as well:
        return Screen.Underworld;
    }
    return (p.location & 0x020000) !== 0 ? Screen.DarkWorld : Screen.LightWorld;
}

function showsOnScreen(p: PlayerPosition, screen: Screen): boolean {
    switch (screen) {
        case Screen.LightWorld:
            return (p.location & 0x020000) === 0;
        case Screen.DarkWorld:
            return (p.location & 0x020000) !== 0;
        case Screen.Underworld:
            return inUnderworldMap(p);
    }
    return false;
}

// nativeWidth is the width of the map's own pixels: the overworld's map image, its areas' thumbnails (a quarter of
// their size, 128 pixels to a screen) or the underworld's rooms' (128 pixels to a room):
function nativeWidth(screen: Screen, areas: boolean): number {
    if (screen === Screen.Underworld) return uwCols * uwRoom / 4;
    return areas ? 8 * areaPixels / 4 : owWidth;
}

// spriteUnits is the size of a pixel of a player's sprites in the map's units: a quarter of a game pixel, as the
// thumbnails of rooms and areas show them. On the game's overworld map image, whose pixels are 16 of the game's,
// that's the thumbnails' scale too: a pixel of the sprites is a quarter of one of the image's.
function spriteUnits(screen: Screen, areas: boolean): number {
    if (screen === Screen.Underworld) return 1;
    return areas ? 1 / 16 : 1 / 4;
}

// mapCoord is where the player is on the map, in the map's units:
function mapCoord(p: PlayerPosition, screen: Screen, g: Geometry): [number, number] {
    const [px, py] = worldCoord(p, screen);
    if (screen === Screen.Underworld) return [px, py];
    return [px / 16 + g.x0, py / 16 + g.y0];
}

// worldCoord is where the player is in the game's pixels: in the underworld, from the top left of room $000, as the
// rooms are laid out on the map; on the overworld, from the top left of the world.
function worldCoord(p: PlayerPosition, screen: Screen): [number, number] {
    if (screen === Screen.Underworld) {
        let px = p.x;
        let py = p.y;
        // during glitched states (e.g. Kiki skip), the Y coordinate can exceed $2000 and the dot would show in the
        // rooms from $100 up, so it wraps:
        if ((p.location & 0x010000) !== 0) {
            if ((p.location & 0xFFFF) < 0x100) {
                py &= 0x1FFF;
            } else if (py >= uwHeight) {
                py = uwHeight;
            }
        }
        // always wrap the X coordinate:
        px &= 0x1FFF;
        return [px, py];
    }

    // where the player last was on the overworld while in a cave or house or dungeon:
    let px = p.lastOverworldX;
    let py = p.lastOverworldY;
    if (p.module === 0x09 || p.module === 0x0B || p.module === 0x10) {
        px = p.x;
        py = p.y;

        if (p.location === 0x000080) {
            if (px < 0x100) {
                // in the master sword grove:
                px += 0x20;
                py += -0x146;
            } else if (px < 0x200) {
                // under the bridge:
                px = Math.trunc((px - 0x108) * 0x40 / 0xe8) + 0xaf0;
                py = Math.trunc((py - 0x018) * 0x50 / 0xa0) + 0xaf0;
            }
        } else if (p.location === 0x000081) {
            // in zora's waterfall:
            px = 0xf50;
            py = 0x213;
        }

        // wrap the coordinates on the overworld:
        px &= 0xfff;
        py &= 0xfff;
    }

    return [px, py];
}

// highlightRects are the rooms or areas the players shown are in, as [c0, r0, c1, r1]; a large area is one rect:
function highlightRects(players: PlayerPosition[], screen: Screen): number[][] {
    const rects: number[][] = [];
    for (const p of players) {
        if (!inGame(p) || !showsOnScreen(p, screen)) continue;

        let c0: number, r0: number, c1: number, r1: number;
        if (screen === Screen.Underworld) {
            const room = p.location & 0xFFFF;
            c0 = c1 = room & 15;
            r0 = r1 = room >> 4;
        } else {
            // overworld areas only, not the caves and houses:
            if ((p.location & 0x010000) !== 0) continue;
            let area = p.location & 0xFF;
            if (area >= 0x80) continue;
            area &= 0x3F;
            const r = area >> 3;
            const c = area & 7;
            c0 = c1 = c;
            r0 = r1 = r;
            // the extent of the large area:
            const block = owBlock(r, c);
            for (let rr = 0; rr < 8; rr++) {
                for (let cc = 0; cc < 8; cc++) {
                    if (owBlock(rr, cc) !== block) continue;
                    c0 = Math.min(c0, cc);
                    c1 = Math.max(c1, cc);
                    r0 = Math.min(r0, rr);
                    r1 = Math.max(r1, rr);
                }
            }
        }

        // players in the same room share the lines:
        if (rects.some(x => x[0] === c0 && x[1] === r0 && x[2] === c1 && x[3] === r1)) continue;
        rects.push([c0, r0, c1, r1]);
    }
    return rects;
}

// locationText is the room (underworld) or area (overworld) the local player is in, if it is on the map shown:
function locationText(p: PlayerPosition | undefined, screen: Screen): string {
    if (!p || !inGame(p)) return "";
    if (screen === Screen.Underworld && showsOnScreen(p, screen)) {
        return "$" + hex(p.location & 0xFFFF, 3);
    }
    if (screen !== Screen.Underworld && showsOnScreen(p, screen) && (p.location & 0x010000) === 0) {
        return "$" + hex(p.location & 0xFF, 2);
    }
    return "";
}

// the CSS color of a SNES BGR555 color, scaled by `scale`:
function cssColor(bgr: number, scale = 1): string {
    const c5 = (v: number) => Math.floor(v * scale);
    const c8 = (v: number) => (v << 3) | (v >> 2);
    const r = c8(c5(bgr & 31));
    const g = c8(c5((bgr >> 5) & 31));
    const b = c8(c5((bgr >> 10) & 31));
    return `rgb(${r}, ${g}, ${b})`;
}

function loadSetting(key: string, def: string): string {
    try {
        return window.localStorage.getItem(key) ?? def;
    } catch {
        return def;
    }
}

function saveSetting(key: string, value: string) {
    try {
        window.localStorage.setItem(key, value);
    } catch {
        // the setting is only a convenience
    }
}

export interface WorldMapProps {
    vm: ViewModel;
    // debug mode: a point of an underworld room can be picked as the warp target:
    debug: boolean;
    target: WarpTarget | null;
    setTarget: (t: WarpTarget | null) => void;
    // warps Link to the target, on a double click:
    warp: (t: WarpTarget) => void;
    // a ring of a colour around these players, by name (the spectator's views):
    highlight?: Map<string, string>;
    // the local player whose game serves the players' sprites; "" for the first:
    session?: string;
}

// useWidth returns the width of an element's content box, following it as it changes:
function useWidth(ref: { current: HTMLElement | null }): number {
    const [width, setWidth] = useState(0);
    useEffect(() => {
        const el = ref.current;
        if (!el || typeof ResizeObserver === "undefined") return;
        const fit = () => {
            const cs = getComputedStyle(el);
            setWidth(el.clientWidth - parseFloat(cs.paddingLeft) - parseFloat(cs.paddingRight));
        };
        const ro = new ResizeObserver(fit);
        ro.observe(el);
        fit();
        return () => ro.disconnect();
    }, [ref.current]);
    return width;
}

// a player on the map: where they are, in the map's units, and in the game's pixels for the zoomed-in view:
interface Placed {
    p: PlayerPosition;
    x: number;
    y: number;
    wx: number;
    wy: number;
}

// spriteAnchor is where a player's sprite image is anchored on the map, in the map's units: at the coordinates it was
// drawn at, when they are of the place the player is shown in, so that it moves with its own frames.
function spriteAnchor(at: Placed, img: SpriteImage, screen: Screen, g: Geometry): [number, number] {
    const p = {...at.p, x: img.x, y: img.y, location: img.location};
    if (!showsOnScreen(p, screen)) return [at.x, at.y];
    return mapCoord(p, screen, g);
}

// spriteWorld is spriteAnchor in the game's pixels, for the zoomed-in view:
export function spriteWorld(at: Placed, img: SpriteImage, screen: Screen): [number, number] {
    const p = {...at.p, x: img.x, y: img.y, location: img.location};
    if (!showsOnScreen(p, screen)) return [at.wx, at.wy];
    return worldCoord(p, screen);
}

// MapPlayers draws the players on the map: each one's sprites, a pixel of them `units` of the map's, or a dot until
// o2 has had them. It re-renders by itself as the sprites change, without the map.
function MapPlayers({placed, store, g, units, cssPerUnit, highlight, screen}: {
    placed: Placed[],
    store: SpriteStore,
    g: Geometry,
    units: number,
    cssPerUnit: number,
    highlight?: Map<string, string>,
    screen: Screen,
}) {
    useStoreVersion(store);
    // sprites shrunk are smoothed; sprites shown larger than their pixels stay sharp:
    const sharp = units * cssPerUnit >= 1;
    return <Fragment>
        {placed.map(placedAt => {
            const {p} = placedAt;
            const img = store.images.get(p.name);
            const ring = highlight?.get(p.name);
            // keyed by the screen too, so that a player doesn't glide across the map when the map changes:
            if (!img) {
                const {x, y} = placedAt;
                return <div key={screen + ":" + p.index}
                            class={"world-map-dot" + (p.local ? " world-map-dot-local" : "")}
                            title={p.name}
                            style={`left: ${x / g.width * 100}%; top: ${y / g.height * 100}%; ` +
                                `background-color: ${cssColor(p.color)}; border-color: ${cssColor(p.color, 0.75)}` +
                                (ring ? `; box-shadow: 0 0 0 3px ${ring}` : "")}/>;
            }
            if (!img.canvas) return null;
            const [x, y] = spriteAnchor(placedAt, img, screen, g);
            const left = x + img.dx * units, top = y + img.dy * units;
            return <SpriteCanvas key={screen + ":" + p.index}
                                 img={img}
                                 class={"world-map-sprite" + (p.local ? " world-map-dot-local" : "")}
                                 title={p.name}
                                 style={`left: ${left / g.width * 100}%; top: ${top / g.height * 100}%; ` +
                                     `width: ${img.w * units / g.width * 100}%; height: ${img.h * units / g.height * 100}%; ` +
                                     `image-rendering: ${sharp ? "pixelated" : "auto"}` +
                                     (ring ? `; filter: drop-shadow(0 0 1px ${ring}) drop-shadow(0 0 1px ${ring}) drop-shadow(0 0 1px ${ring})` : "")}/>;
        })}
    </Fragment>;
}

// owOrigin is where an overworld area starts in the overworld's coordinates, the same in both worlds:
function owOrigin(area: number): [number, number] {
    return [(area & 7) * areaPixels, ((area >> 3) & 7) * areaPixels];
}

// the room or area and point of it under the cursor, and where the lens goes:
interface Hover {
    place: Place;
    px: number;
    py: number;
    left: number;
    top: number;
    flipX: boolean;
    flipY: boolean;
}

export function WorldMap({vm, debug, target, setTarget, warp, highlight, session}: WorldMapProps) {
    const players = (vm["game/positions"] || []) as PlayerPosition[];
    const local = players.find(p => p.local);

    const [auto, setAuto] = useState(() => loadSetting(autoKey, "1") === "1");
    const [picked, setPicked] = useState(() => (parseInt(loadSetting(screenKey, "0"), 10) || 0) as Screen);
    // the light and dark worlds drawn from their areas instead of the game's map image:
    const [areas, setAreas] = useState(() => loadSetting(areasKey, "0") === "1");
    // the map's scale, a whole multiple of its pixels, or 0 to fit the page's width:
    const [scale, setScale] = useState(() => {
        const n = parseInt(loadSetting(scaleKey, "0"), 10);
        return mapScales.includes(n) ? n : 0;
    });
    // the screen the Auto checkbox last followed the local player to:
    const [followed, setFollowed] = useState(Screen.LightWorld);
    useEffect(() => {
        if (local && inGame(local)) {
            setFollowed(screenFor(local));
        }
    }, [local?.location, local?.module]);
    const screen = auto ? followed : picked;

    // the map images, reloaded when another ROM is loaded; the images that failed to load:
    const romKey = vm.rom?.isLoaded ? encodeURIComponent(vm.rom.name || "") : "";
    const [failed, setFailed] = useState({} as { [url: string]: boolean });
    const urls = [
        `/rom/lightworld.png?r=${romKey}`,
        `/rom/darkworld.png?r=${romKey}`,
    ];
    useEffect(() => setFailed({}), [romKey]);
    const uw = useUnderworldStream(romKey);
    // the players' sprites:
    const sprites = useSpriteStore(session ?? "", !!romKey);
    // the overworld's areas, for the Areas checkbox and the zoomed-in view (and picking a point of one in debug mode):
    const ow = useOverworldStream(romKey);
    const owAreas = areas && screen !== Screen.Underworld;
    const stream = screen === Screen.Underworld ? uw : ow;

    // the zoomed-in view under the cursor, and picking a warp target with it in debug mode:
    const frame = useRef<HTMLDivElement>(null);
    // the room the map has, which only the page's width decides:
    const axes = useRef<HTMLDivElement>(null);
    const room = useWidth(axes);
    const [hover, setHover] = useState<Hover | null>(null);
    const snapped = useRef<WarpTarget | null>(null);
    const zooming = stream.id !== 0;
    const picking = debug && zooming;
    useEffect(() => {
        if (!zooming) setHover(null);
    }, [zooming]);
    useEffect(() => {
        if (!picking) snapped.current = null;
    }, [picking]);
    useEffect(() => {
        if (!debug) return;
        const onKey = (e: KeyboardEvent) => {
            if (e.key === "Escape") setTarget(null);
        };
        window.addEventListener("keydown", onKey);
        return () => window.removeEventListener("keydown", onKey);
    }, [debug]);

    const onPointerMove = (e: PointerEvent) => {
        const el = frame.current;
        if (!zooming || !el) return;
        const rect = el.getBoundingClientRect();
        const g = geometryFor(screen, areas);
        const mx = (e.clientX - rect.left) / rect.width * g.width;
        const my = (e.clientY - rect.top) / rect.height * g.height;
        let place: Place, px: number, py: number;
        if (screen === Screen.Underworld) {
            const c = Math.floor(mx / uwRoom);
            const r = Math.floor(my / uwRoom);
            place = {kind: "room", id: r * uwCols + c};
            if (!uwHasRoom(r, c)) {
                setHover(null);
                return;
            }
            px = mx - c * uwRoom;
            py = my - r * uwRoom;
        } else {
            // the inverse of mapCoord, in the overworld's coordinates:
            const wx = (mx - g.x0) * 16;
            const wy = (my - g.y0) * 16;
            const c = Math.floor(wx / areaPixels);
            const r = Math.floor(wy / areaPixels);
            if (c < 0 || c > 7 || r < 0 || r > 7) {
                setHover(null);
                return;
            }
            const area = owBlock(r, c) | (screen === Screen.DarkWorld ? 0x40 : 0);
            const [ox, oy] = owOrigin(area);
            place = {kind: "area", id: area};
            px = wx - ox;
            py = wy - oy;
        }
        if (!stream.items.has(place.id)) {
            setHover(null);
            return;
        }
        const left = e.clientX - rect.left;
        const top = e.clientY - rect.top;
        setHover({
            place,
            px,
            py,
            left,
            top,
            flipX: left > rect.width / 2,
            flipY: top > rect.height / 2,
        });
    };
    // the point under the cursor, if Link can be placed there:
    const pointed = (): WarpTarget | null => {
        if (!picking || !hover || !snapped.current) return null;
        const p = targetPlace(snapped.current);
        if (p.kind !== hover.place.kind || p.id !== hover.place.id) return null;
        return snapped.current;
    };
    const onClick = () => {
        const t = pointed();
        if (!t) return;
        setTarget(t);
        if (auto) {
            // keep showing the map the target is on:
            setPicked(screen);
            saveSetting(screenKey, screen.toString());
            setAuto(false);
            saveSetting(autoKey, "0");
        }
    };

    const g = geometryFor(screen, areas);
    const rects = highlightRects(players, screen);

    // the map's width: a whole multiple of its pixels, the most that fit the page's width when fitting it (or all of
    // the width if not even one does), or as picked (scrolling across if wider than the page):
    const native = nativeWidth(screen, areas);
    const fit = Math.floor(room / native);
    const frameWidth = scale > 0 ? scale * native : (fit >= 1 ? fit * native : Math.max(room, 1));
    const units = spriteUnits(screen, areas);
    const placed: Placed[] = players.filter(p => inGame(p) && showsOnScreen(p, screen)).map(p => {
        const [x, y] = mapCoord(p, screen, g);
        const [wx, wy] = worldCoord(p, screen);
        return {p, x, y, wx, wy};
    });
    const loc = locationText(local, screen);

    const axisTop: { text: string, at: number }[] = [];
    for (let c = 0; c < g.cols; c++) {
        axisTop.push({
            text: screen === Screen.Underworld ? "$xx" + hex(c, 1) : "$x" + hex(c, 1),
            at: (g.x0 + g.cell * (c + 0.5)) / g.width * 100,
        });
    }
    const axisLeft: { text: string, at: number }[] = [];
    for (let r = 0; r < g.rows; r++) {
        axisLeft.push({
            // the underworld's rooms of the row, or the first area of the row; the dark world's areas are $40 and up:
            text: screen === Screen.Underworld
                ? "$" + hex(r, 2) + "x"
                : "$" + hex(r * 8 + (screen === Screen.DarkWorld ? 0x40 : 0), 2),
            at: (g.y0 + g.cell * (r + 0.5)) / g.height * 100,
        });
    }

    return <div class="world-map">
        <div class="world-map-controls">
            <select value={screen}
                    disabled={auto}
                    onChange={e => {
                        const s = parseInt((e.target as HTMLSelectElement).value, 10) as Screen;
                        setPicked(s);
                        saveSetting(screenKey, s.toString());
                    }}>
                {screenNames.map((name, i) => <option value={i}>{name}</option>)}
            </select>
            <label title="The map's scale: a whole multiple of its pixels (the overworld map's, or the rooms' and areas' thumbnails, a quarter of the game's pixels), or fitted to the page's width">
                scale:&nbsp;<select value={scale}
                                    onChange={e => {
                                        const n = parseInt((e.target as HTMLSelectElement).value, 10);
                                        setScale(n);
                                        saveSetting(scaleKey, n.toString());
                                    }}>
                {mapScales.map(n => <option value={n}>{n === 0 ? "fit width" : `${n}x`}</option>)}
            </select>
            </label>
            <label title="Draw the light and dark worlds from their areas, as the underworld is from its rooms, instead of the game's map image">
                <input type="checkbox"
                       checked={areas}
                       disabled={screen === Screen.Underworld}
                       onChange={e => {
                           const checked = (e.target as HTMLInputElement).checked;
                           setAreas(checked);
                           saveSetting(areasKey, checked ? "1" : "0");
                       }}/>Areas
            </label>
            <span class="world-map-location mono"
                  title="The room (underworld) or area (overworld) you are in">{loc}</span>
            <label title="Show the map you are on">
                <input type="checkbox"
                       checked={auto}
                       onChange={e => {
                           const checked = (e.target as HTMLInputElement).checked;
                           if (!checked) {
                               // keep showing the map it followed to:
                               setPicked(screen);
                               saveSetting(screenKey, screen.toString());
                           }
                           setAuto(checked);
                           saveSetting(autoKey, checked ? "1" : "0");
                       }}/>Auto
            </label>
        </div>
        {!romKey ? <div class="world-map-empty">Load a ROM to see the map.</div> : (
            <div class={"world-map-axes" + (scale > 0 ? " world-map-axes-scroll" : "")} ref={axes}>
                <div class={"world-map-frame" + (picking ? " world-map-picking" : "")}
                     ref={frame}
                     onPointerMove={onPointerMove}
                     onPointerLeave={() => setHover(null)}
                     onClick={onClick}
                     onDblClick={e => {
                         // the clicks before it already picked the point:
                         const t = pointed();
                         if (!t) return;
                         e.preventDefault();
                         warp(t);
                     }}
                     onContextMenu={e => {
                         if (picking && target) {
                             e.preventDefault();
                             setTarget(null);
                         }
                     }}
                     style={`aspect-ratio: ${g.width} / ${g.height}; width: ${frameWidth}px; flex: none`}>
                    {urls.map((url, i) => (
                        <img key={i}
                             src={url}
                             alt=""
                             class="pixelated"
                             style={`display: ${i === screen && !owAreas && !failed[url] ? "block" : "none"}`}
                             onError={() => setFailed(f => ({...f, [url]: true}))}
                             onLoad={() => setFailed(f => (f[url] ? {...f, [url]: false} : f))}/>
                    ))}
                    <div class="world-map-rooms"
                         style={`display: ${screen === Screen.Underworld ? "block" : "none"}; filter: ${underworldFilter}`}>
                        {uw.id !== 0 && Array.from(uw.items).map(room => (
                            <img key={uw.id + ":" + room}
                                 src={roomImageURL(uw.id, room, false)}
                                 alt=""
                                 style={`left: ${(room % uwCols) / uwCols * 100}%; top: ${Math.floor(room / uwCols) / uwRows * 100}%; ` +
                                     `width: ${100 / uwCols}%; height: ${100 / uwRows}%`}/>
                        ))}
                    </div>
                    <div class="world-map-rooms"
                         style={`display: ${owAreas ? "block" : "none"}; filter: ${underworldFilter}`}>
                        {ow.id !== 0 && Array.from(ow.items)
                            .filter(a => (a & 0x40) === (screen === Screen.DarkWorld ? 0x40 : 0))
                            .map(a => {
                                // a large area is 2x2 screens:
                                const size = owLarge[a & 0x3F] ? 2 : 1;
                                return <img key={ow.id + ":" + a}
                                            src={areaThumbURL(ow.id, a)}
                                            alt=""
                                            style={`left: ${(a & 7) / 8 * 100}%; top: ${((a >> 3) & 7) / 8 * 100}%; ` +
                                                `width: ${size / 8 * 100}%; height: ${size / 8 * 100}%`}/>;
                            })}
                    </div>
                    {!owAreas && screen !== Screen.Underworld && failed[urls[screen]] &&
                        <div class="world-map-empty">The map could not be drawn from this ROM.</div>}
                    {screen === Screen.Underworld && uw.error &&
                        <div class="world-map-empty">The map could not be drawn from this ROM: {uw.error}</div>}
                    {screen === Screen.Underworld && !uw.done &&
                        <div class="world-map-progress">Drawing the rooms… {uw.items.size}</div>}
                    {owAreas && ow.error &&
                        <div class="world-map-empty">The map could not be drawn from this ROM: {ow.error}</div>}
                    {!owAreas && screen !== Screen.Underworld && debug && ow.error &&
                        <div class="world-map-progress">The areas could not be drawn from this ROM: {ow.error}</div>}
                    {screen !== Screen.Underworld && (debug || areas) && romKey && !ow.done &&
                        <div class="world-map-progress">Drawing the areas… {ow.items.size}</div>}
                    <svg viewBox={`0 0 ${g.width} ${g.height}`} preserveAspectRatio="none">
                        <path d={gridPath(screen, g)} stroke={gridColor} stroke-width={1} fill="none"
                              vector-effect="non-scaling-stroke" shape-rendering="crispEdges"/>
                        {rects.map(([c0, r0, c1, r1]) => (
                            <rect x={g.x0 + g.cell * c0} y={g.y0 + g.cell * r0}
                                  width={g.cell * (c1 - c0 + 1)} height={g.cell * (r1 - r0 + 1)}
                                  stroke={highlightColor} stroke-width={1} fill="none"
                                  vector-effect="non-scaling-stroke" shape-rendering="crispEdges"/>
                        ))}
                        {debug && target && target.kind === "room" && screen === Screen.Underworld && (() => {
                            // the warp target: where Link's feet will be, and a ring around it to find it:
                            const x = (target.room % uwCols) * uwRoom + target.x;
                            const y = Math.floor(target.room / uwCols) * uwRoom + target.y;
                            return <g class="world-map-target">
                                <circle cx={x + 8} cy={y + 16} r={48} fill="none" stroke="rgb(0, 255, 0)" stroke-width={2}
                                        vector-effect="non-scaling-stroke"/>
                                <rect x={x} y={y + 8} width={16} height={16} fill="rgb(0, 255, 0)"/>
                            </g>;
                        })()}
                        {debug && target && target.kind === "area" &&
                            screen === ((target.area & 0x40) ? Screen.DarkWorld : Screen.LightWorld) && (() => {
                                // the same in the overworld map's units, 16 pixels each:
                                const [ox, oy] = owOrigin(target.area);
                                const x = (ox + target.x) / 16 + g.x0;
                                const y = (oy + target.y) / 16 + g.y0;
                                return <g class="world-map-target">
                                    <circle cx={x + 0.5} cy={y + 1} r={4} fill="none" stroke="rgb(0, 255, 0)"
                                            stroke-width={2} vector-effect="non-scaling-stroke"/>
                                    <rect x={x} y={y + 0.5} width={1} height={1} fill="rgb(0, 255, 0)"/>
                                </g>;
                            })()}
                    </svg>
                    {axisTop.map(a => (<Fragment key={"c" + a.text}>
                        <div class="world-map-axis world-map-axis-top" style={`left: ${a.at}%; color: ${axisColor}`}>{a.text}</div>
                        <div class="world-map-axis world-map-axis-bottom" style={`left: ${a.at}%; color: ${axisColor}`}>{a.text}</div>
                    </Fragment>))}
                    {axisLeft.map(a => (<Fragment key={"r" + a.text}>
                        <div class="world-map-axis world-map-axis-left" style={`top: ${a.at}%; color: ${axisColor}`}>{a.text}</div>
                        <div class="world-map-axis world-map-axis-right" style={`top: ${a.at}%; color: ${axisColor}`}>{a.text}</div>
                    </Fragment>))}
                    {zooming && hover && <WarpLens mapId={stream.id} place={hover.place} px={hover.px} py={hover.py}
                                                   drawn={id => stream.items.has(id)} debug={debug}
                                                   left={hover.left} top={hover.top}
                                                   flipX={hover.flipX} flipY={hover.flipY}
                                                   players={placed} sprites={sprites}
                                                   spriteAt={(q, img) => spriteWorld(q as Placed, img, screen)}
                                                   onSnap={t => {
                                                       snapped.current = t;
                                                   }}/>}
                    <MapPlayers placed={placed} store={sprites} g={g} units={units} cssPerUnit={frameWidth / g.width}
                                highlight={highlight} screen={screen}/>
                </div>
            </div>
        )}
    </div>;
}
