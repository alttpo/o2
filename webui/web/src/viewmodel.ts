// this view-model data comes from websocket JSON:
import {CommandHandler} from "./index";
import {JSX} from "preact";

export interface ViewModel {
    [k: string]: any;

    status?: string;
    sessions?: SessionsViewModel;
    debug?: DebugViewModel;
    snes?: SNESViewModel;
    rom?: ROMViewModel;
    server?: ServerViewModel;
    game?: GameViewModel;
}

// debug mode, switched on the /debug page for every local player at once:
export interface DebugViewModel {
    debugMode: boolean;
}

export interface TimestampedNotification {
    t: string; // timestamp
    m: string; // message
}

// the local players, each with their own SNES and their own view models named "p/<id>/...":
export interface SessionsViewModel {
    sessions: { id: string }[];
}

export interface SNESViewModel {
    drivers: DriverViewModel[];
    isConnected: boolean;
}

export interface DriverViewModel {
    name: string;

    displayName: string;
    displayDescription: string;
    displayOrder: number;

    devices: DeviceViewModel[];
    selectedDevice: string;
    // the id of the other local player connected to each device they are connected to, by device id:
    devicesInUse?: { [deviceId: string]: string };

    isConnected: boolean;
}

export interface DeviceViewModel {
    id: string;
    displayName: string;

    [k: string]: any;
}

export interface ROMViewModel {
    isLoaded: boolean;

    name: string;
    title: string;
    region: string;
    version: string;
    // the name of the O2 patched ROM, including the O2 patch version; the Boot command uses it if filename is blank:
    patchedFilename?: string;
    // the O2 patch version the ROM was patched with:
    patchVersion?: string;

    folder: string;
    filename: string;
}

export interface ServerViewModel {
    isConnected: boolean;

    hostName: string;
    groupName: string;
    password: string;
    playerName: string;
    team: number;
    // join hidden and receive-only, to watch the players; the SNES isn't used meanwhile:
    spectator?: boolean;
}

export interface GameViewModel {
    isCreated: boolean;
    gameName: string;
    // set once the SNES is confirmed to be running the ROM that O2 patched:
    romVerified?: boolean;
    // why the ROM is not verified, or that it is:
    romStatus?: string;
}

export interface GameALTTPViewModel extends GameViewModel {
    playerColor: number;
    syncItems: boolean;
    syncDungeonItems: boolean;
    syncProgress: boolean;
    syncHearts: boolean;
    syncSmallKeys: boolean;
    syncUnderworld: boolean;
    syncOverworld: boolean;
    syncUnderworldLocal: boolean;
    syncOverworldLocal: boolean;
    syncTorches: boolean;
    syncRupees: boolean;
    syncBombs: boolean;
    syncArrows: boolean;
    syncEnemiesKilled: boolean;
    killDeadEnemies: boolean;
    syncSfx: boolean;
    disableBgMusic: boolean;
    syncChests: boolean;
    syncTunicColor: boolean;
    syncSprites: boolean;
    // switched on the /debug page: the game view can change what the player has (see games/alttp/debugsections.tsx):
    debugMode?: boolean;
}

export type GameViewProps = {
    ch: CommandHandler;
    vm: ViewModel;
    // the players the page's Spectate views show, by name, with their views' colours, for the map to ring:
    highlight?: Map<string, string>;
};

export type GameViewComponent = ({ch, vm, highlight}: GameViewProps) => JSX.Element;
