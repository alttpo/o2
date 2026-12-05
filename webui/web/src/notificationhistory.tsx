import {Fragment} from "preact";
import {useEffect, useLayoutEffect, useRef, useState} from "preact/hooks";
import {TimestampedNotification, ViewModel} from "./viewmodel";

// localStorage key of the height the user resized the notification history to:
const historyHeightKey = "o2.alttp.notificationHistoryHeight";

// NotificationHistory shows a local player's notifications ("updates"): the game's, and the errors of loading or
// patching a ROM, which come with or without a game.
export function NotificationHistory({vm}: { vm: ViewModel }) {
    const history = (vm["game/notification/history"] || []) as TimestampedNotification[];
    const ref = useRef<HTMLDivElement>(null);
    // the height the user resized the notification history to, kept in this browser:
    const [height] = useState(() => {
        try {
            return parseInt(window.localStorage.getItem(historyHeightKey) || "", 10) || 0;
        } catch {
            return 0;
        }
    });

    useLayoutEffect(() => {
        // scroll to bottom:
        if (ref.current) {
            ref.current.scrollTop = ref.current.scrollHeight;
        }
    }, [vm["game/notification/history"]]);

    useEffect(() => {
        const el = ref.current;
        if (!el || typeof ResizeObserver === "undefined") return;
        let last = el.offsetHeight;
        const ro = new ResizeObserver(() => {
            // every element is box-sizing: border-box, so offsetHeight is the inline height to restore:
            const h = el.offsetHeight;
            if (h === last || h === 0) return;
            last = h;
            try {
                window.localStorage.setItem(historyHeightKey, h.toString());
            } catch {
                // the height is only a convenience
            }
        });
        ro.observe(el);
        return () => ro.disconnect();
    }, []);

    return <div>
        <div>updates:</div>
        <div ref={ref}
             class="notification-history"
             style={height ? `height: ${height}px` : ""}>
            {history.map((h, index) => (<Fragment key={index}>
                <span><span style="font-family: monospace; font-size: 0.8rem">{h.t}</span>&nbsp;&ndash;&nbsp;{h.m}</span>
            </Fragment>))}
        </div>
    </div>;
}
