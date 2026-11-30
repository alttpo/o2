import {GameViewComponent, GameViewProps} from "./viewmodel";

// import specific game views:
import {GameViewALTTP} from "./games/alttp";

const gameViews: { [gameName: string]: GameViewComponent } = {
    "ALTTP": GameViewALTTP
};

function GameView({ch, vm, highlight}: GameViewProps) {
    if (!vm.game.isCreated) {
        return <h2>No game ROM selected!</h2>;
    }

    // route to specific game view based on `gameName`:
    const DynamicGameView = gameViews[vm.game.gameName];
    return <div>
        <DynamicGameView ch={ch} vm={vm} highlight={highlight}/>
    </div>;
}

export default ({ch, vm, highlight}: GameViewProps) => <GameView ch={ch} vm={vm} highlight={highlight}/>;
