// The players' sprites on the world map: the backend draws each player's sprite list (Link, his follower and what he
// carries, throws and swings) as the Spectate views do, and sends it over /ws/spectate/map whenever it changes (see
// games/alttp/spectate/mapsprites.go). Each image is placed relative to the player's coordinates, which the map
// places the player by.
import {useEffect, useRef, useState} from "preact/hooks";

// SpriteImage is a player's sprites: the image's top left corner relative to the player's coordinates, in the game's
// pixels, and the image.
export interface SpriteImage {
    dx: number;
    dy: number;
    w: number;
    h: number;
    canvas: HTMLCanvasElement;
}

// SpriteStore keeps the players' latest sprite images, by name, and tells its listeners once a frame when any
// changed.
export class SpriteStore {
    readonly images = new Map<string, SpriteImage>();
    version = 0;
    private listeners = new Set<() => void>();
    private frame = 0;

    subscribe(f: () => void): () => void {
        this.listeners.add(f);
        return () => this.listeners.delete(f);
    }

    // set decodes a message: `u16 name length, name, i16 dx, i16 dy, u16 width, u16 height`, then RGBA pixels:
    set(buf: ArrayBuffer) {
        const dv = new DataView(buf);
        if (buf.byteLength < 2) return;
        const n = dv.getUint16(0, true);
        if (buf.byteLength < 2 + n + 8) return;
        const name = new TextDecoder().decode(new Uint8Array(buf, 2, n));
        let o = 2 + n;
        const dx = dv.getInt16(o, true), dy = dv.getInt16(o + 2, true);
        const w = dv.getUint16(o + 4, true), h = dv.getUint16(o + 6, true);
        o += 8;
        if (w === 0 || h === 0 || buf.byteLength < o + w * h * 4) {
            this.images.delete(name);
        } else {
            const canvas = document.createElement("canvas");
            canvas.width = w;
            canvas.height = h;
            const ctx = canvas.getContext("2d");
            if (!ctx) return;
            ctx.putImageData(new ImageData(new Uint8ClampedArray(buf, o, w * h * 4), w, h), 0, 0);
            this.images.set(name, {dx, dy, w, h, canvas});
        }
        if (!this.frame) {
            this.frame = requestAnimationFrame(() => {
                this.frame = 0;
                this.version++;
                this.listeners.forEach(f => f());
            });
        }
    }

    clear() {
        this.images.clear();
        if (this.frame) cancelAnimationFrame(this.frame);
        this.frame = 0;
    }
}

// useSpriteStore connects to the players' sprites of the local player `session` ("" for the first) while enabled,
// reconnecting with backoff.
export function useSpriteStore(session: string, enabled: boolean): SpriteStore {
    const store = useRef<SpriteStore>(new SpriteStore());
    useEffect(() => {
        if (!enabled) return;
        const s = store.current;
        let ws: WebSocket | null = null;
        let closed = false;
        let backoff = 250;
        let timer = 0;
        const connect = () => {
            if (closed) return;
            const proto = location.protocol === "https:" ? "wss:" : "ws:";
            const q = session ? `?p=${encodeURIComponent(session)}` : "";
            ws = new WebSocket(`${proto}//${location.host}/ws/spectate/map${q}`);
            ws.binaryType = "arraybuffer";
            ws.onopen = () => {
                backoff = 250;
            };
            ws.onmessage = e => {
                if (e.data instanceof ArrayBuffer) s.set(e.data);
            };
            ws.onclose = () => {
                if (closed) return;
                timer = window.setTimeout(connect, backoff);
                backoff = Math.min(backoff * 2, 5000);
            };
        };
        connect();
        return () => {
            closed = true;
            if (timer) window.clearTimeout(timer);
            ws?.close();
            s.clear();
        };
    }, [session, enabled]);
    return store.current;
}

// useStoreVersion re-renders the component whenever the store's images change, and returns their version.
export function useStoreVersion(store: SpriteStore): number {
    const [version, setVersion] = useState(store.version);
    useEffect(() => store.subscribe(() => setVersion(store.version)), [store]);
    return version;
}

// SpriteCanvas shows a sprite image, sized by its style.
export function SpriteCanvas({img, style, title, class: cls}: {
    img: SpriteImage,
    style: string,
    title?: string,
    class?: string
}) {
    const ref = useRef<HTMLCanvasElement>(null);
    useEffect(() => {
        const c = ref.current;
        const ctx = c?.getContext("2d");
        if (!c || !ctx) return;
        ctx.clearRect(0, 0, c.width, c.height);
        ctx.drawImage(img.canvas, 0, 0);
    }, [img]);
    return <canvas ref={ref} width={img.w} height={img.h} class={cls} style={style} title={title}/>;
}
