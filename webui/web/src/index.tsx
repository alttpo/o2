import 'preact/debug';
import {Component, createRef, Fragment, h, render} from "preact";

// @ts-ignore
import ReactHintFactory from 'react-hint'
import {ViewModel} from './viewmodel';
import SNESView from "./snesview";
import ROMView, {PatchView} from "./romview";
import ServerView from "./serverview";
import GameView from "./gameview";
import {NotificationHistory} from "./notificationhistory";
import DebugApp from "./games/alttp/debugview";
import {CommandHandler, ConnectionLost, sessionIds, sessionViewModel, useConnection} from "./connection";
import {useState} from "preact/hooks";
import {SpectateSection, viewColors, ViewState} from "./games/alttp/spectate";

const ReactHint = ReactHintFactory({Component, createElement: h, createRef: createRef})


export {CommandHandler};

export class TopLevelProps {
    ch: CommandHandler;
    vm: ViewModel;
}

// goStatus is whether a local player is ready to play: connected to their SNES and the server, with a game ROM
// selected and the SNES running the ROM O2 patched.
function goStatus(vm: ViewModel) {
    const snesGo = vm.snes?.isConnected || false;
    const serverGo = vm.server?.isConnected || false;
    const romGo = vm.game?.isCreated || false;
    const romStatus = romGo ? "" : "select a game ROM";

    // the patch version can only be checked once the SNES is a GO; until then, or while waiting for the SNES to
    // respond, there is nothing useful to report:
    const patchGo = (snesGo && vm.game?.isCreated && vm.game?.romVerified) || false;
    const rawPatchStatus = vm.game?.romStatus || "";
    const patchError = (snesGo && vm.game?.isCreated && !patchGo
        && !rawPatchStatus.startsWith("waiting to read")
        && !rawPatchStatus.includes("no response from the SNES")) ? rawPatchStatus : "";

    return {snesGo, serverGo, romGo, romStatus, patchGo, patchError};
}

const Go = ({go}: { go: boolean }) =>
    go ? <span style="color: green">🟢 GO</span> : <span style="color: red">⭕ NO GO</span>;

// playerLabel names a local player's tab: their player name, or their number until they have one:
function playerLabel(vm: ViewModel, id: string): string {
    return vm.server?.playerName?.trim() || `Player ${id}`;
}

// PlayerPage is the page of one local player: their SNES, the server, the ROM and the game.
function PlayerPage({ch, vm, highlight}: TopLevelProps & { highlight?: Map<string, string> }) {
    // two sections per row, which shrink instead of being widened by their controls:
    const halfStyle = "flex: 0 0 50%; box-sizing: border-box; min-width: 0";
    const {snesGo, serverGo, romGo, romStatus, patchGo, patchError} = goStatus(vm);

    return (
        <div class="flex-wrap">
            <div class="content" style={halfStyle}>
                <SNESView ch={ch} vm={vm}/>
            </div>

            <div class="content" style={halfStyle}>
                <ServerView ch={ch} vm={vm}/>
            </div>

            <div class="content" style={halfStyle}>
                <ROMView ch={ch} vm={vm}/>
            </div>

            <div class="content" style={halfStyle}>
                <PatchView ch={ch} vm={vm} patchError={patchError}/>
            </div>

            <div class="content" style="width: 100%; display: flex">
                <div style="flex: 1 0 0%">
                    <span>SNES:&nbsp;</span><Go go={snesGo}/>
                </div>
                <div style="flex: 1 0 0%">
                    <span>Server:&nbsp;</span><Go go={serverGo}/>
                </div>
                <div style="flex: 1 0 0%" title={romStatus}>
                    <span>ROM:&nbsp;</span><Go go={romGo}/>
                    {!romGo && romStatus && <div style="color: red; font-size: smaller">{romStatus}</div>}
                </div>
                <div style="flex: 1 0 0%" title={patchError}>
                    <span>Patch:&nbsp;</span><Go go={patchGo}/>
                </div>
                <div style="flex: 0 0 15%">
                    <a href="/log.txt" style="float: right">Download Logs</a>
                </div>
            </div>

            <hr/>

            {vm.game?.isCreated ? (
                <div class="content flex-1">
                    <GameView ch={ch} vm={vm} highlight={highlight}/>
                </div>
            ) : vm["game/notification/history"]?.length > 0 && (
                // without a game, why loading or patching the ROM failed:
                <div class="content flex-1">
                    <NotificationHistory vm={vm}/>
                </div>
            )}
        </div>
    );
}

// selectedPlayerKey is the localStorage key of the local player whose tab was selected last:
const selectedPlayerKey = "o2.selectedPlayer";

// PlayerTabs shows a tab for each local player, and a summary of whether each is ready when there are several.
// Clicking a player's summary row selects their tab too.
function PlayerTabs({ch, vm, ids, selected, select}: {
    ch: CommandHandler, vm: ViewModel, ids: string[], selected: string, select: (id: string) => void
}) {
    // the player whose removal is being confirmed, so that a stray click doesn't disconnect a player:
    const [confirmRemove, setConfirmRemove] = useState("");
    const several = ids.length > 1;

    return (
        <Fragment>
            {several && (
                <div class="content player-summary" style="width: 100%">
                    {ids.map(id => {
                        const pvm = sessionViewModel(vm, id);
                        const {snesGo, serverGo, romGo, patchGo} = goStatus(pvm);
                        return (
                            <div key={id} class={"player-summary-row" + (id === selected ? " selected" : "")}
                                 onClick={() => select(id)}>
                                <span class="player-summary-name">{playerLabel(pvm, id)}</span>
                                <span>SNES:&nbsp;<Go go={snesGo}/></span>
                                <span>Server:&nbsp;<Go go={serverGo}/></span>
                                <span>ROM:&nbsp;<Go go={romGo}/></span>
                                <span>Patch:&nbsp;<Go go={patchGo}/></span>
                            </div>
                        );
                    })}
                </div>
            )}
            <div class="player-tabs">
                {ids.map(id => (
                    <div key={id} class={"player-tab" + (id === selected ? " selected" : "")}
                         onClick={() => select(id)}>
                        {playerLabel(sessionViewModel(vm, id), id)}
                        {several && (confirmRemove === id
                            ? <button type="button" class="player-tab-remove"
                                      title="Disconnect this player from the SNES and the server and remove them"
                                      onClick={e => {
                                          e.stopPropagation();
                                          setConfirmRemove("");
                                          ch.command("sessions", "remove", {id});
                                      }}>Remove?</button>
                            : <span class="player-tab-close" title="Remove this player"
                                    onClick={e => {
                                        e.stopPropagation();
                                        setConfirmRemove(id);
                                    }}>✕</span>)}
                    </div>
                ))}
                <div class="player-tab player-tab-add"
                     title="Add a player on another SNES, with the same ROM; they start with the first player's server and group and connect on their own"
                     onClick={() => ch.command("sessions", "add", {})}>+ Add player</div>
            </div>
        </Fragment>
    );
}

const App = () => {
    const {ch, lost, mainWrapper, vm} = useConnection();

    const ids = sessionIds(vm);
    const [selectedId, setSelectedId] = useState(() => {
        try {
            return window.localStorage.getItem(selectedPlayerKey) || "";
        } catch {
            return "";
        }
    });
    const select = (id: string) => {
        setSelectedId(id);
        try {
            window.localStorage.setItem(selectedPlayerKey, id);
        } catch {
        }
    };
    // a removed player's tab falls back to the first player's:
    const selected = ids.includes(selectedId) ? selectedId : ids[0];

    const pvm = sessionViewModel(vm, selected);
    const pch = ch.forSession(selected);

    // the page's Spectate views, for the map to ring their players in the views' colours:
    const [spectated, setSpectated] = useState<ViewState[]>([]);
    const highlight = new Map(spectated.map(v => [v.player, viewColors[v.id]]));

    return (
        <Fragment>
            <div id="main-wrapper" ref={mainWrapper} class={lost ? "disabled" : ""}>
                <header>
                    <section class="rounded darken padded squeeze">
                        <h1>O2{ (vm.o2?.version) ? " " + vm.o2?.version : ""}{
                            (pvm.game?.isCreated || false) ? " - " + pvm.game.gameName : ""
                        }</h1>
                    </section>
                </header>
                <section class="squeeze">
                    <PlayerTabs ch={ch} vm={vm} ids={ids} selected={selected} select={select}/>
                    {/* the player's views keep their own state, so each player gets theirs: */}
                    <PlayerPage key={selected} ch={pch} vm={pvm} highlight={highlight}/>
                    {/* the views of the players are the page's, below the selected player's map, not a player tab's:
                        each view's socket is opened once whichever tab is selected */}
                    <SpectateSection vm={vm} ids={ids} onViews={setSpectated}/>
                </section>
                <ReactHint autoPosition events/>
                {/* tooltips with a link in them, which stay open while the mouse is over them so it can be clicked: */}
                <ReactHint autoPosition events persist
                           attribute="data-rhl"
                           onRenderContent={(target: HTMLElement, content: string) => (
                               <div class="react-hint__content">
                                   {content} <a href={target.getAttribute('data-rhl-href')}
                                                target="_blank">{target.getAttribute('data-rhl-link')}</a>.
                               </div>
                           )}/>
            </div>
            {lost && <ConnectionLost/>}
        </Fragment>
    );
}

document.addEventListener(
    "DOMContentLoaded",
    ev => {
        console.log("DOMContentLoaded");
        // the debug page is served by the same web app:
        const isDebugPage = window.location.pathname.replace(/\/+$/, "") === "/debug";
        render(isDebugPage ? <DebugApp/> : <App/>, document.querySelector('#app'));
    }
);
