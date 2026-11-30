package engine

import (
	"fmt"
	"o2/interfaces"
	"sync/atomic"
)

// debugView is the root's view of debug mode, which the /debug page switches for every local player at once.
const debugView = "debug"

// DebugViewModel shows whether debug mode is on; its setField command switches it for every local player's game.
type DebugViewModel struct {
	root *Root

	commands map[string]interfaces.Command

	// SetDebugMode marks it dirty outside of the root's update:
	isDirty atomic.Bool

	DebugMode bool `json:"debugMode"`
}

func NewDebugViewModel(root *Root) *DebugViewModel {
	v := &DebugViewModel{root: root}
	v.isDirty.Store(true)
	v.commands = map[string]interfaces.Command{
		"setField": &setDebugFieldCmd{v},
	}
	return v
}

func (v *DebugViewModel) Update() {
	if on := v.root.DebugMode(); on != v.DebugMode {
		v.DebugMode = on
		v.isDirty.Store(true)
	}
}

func (v *DebugViewModel) IsDirty() bool { return v.isDirty.Load() }
func (v *DebugViewModel) ClearDirty()   { v.isDirty.Store(false) }
func (v *DebugViewModel) MarkDirty()    { v.isDirty.Store(true) }

func (v *DebugViewModel) CommandFor(command string) (ce interfaces.Command, err error) {
	var ok bool
	ce, ok = v.commands[command]
	if !ok {
		err = fmt.Errorf("debugviewmodel: no command '%s' found", command)
	}
	return
}

type setDebugFieldCmd struct{ v *DebugViewModel }
type setDebugFieldArgs struct {
	DebugMode *bool `json:"debugMode"`
}

func (c *setDebugFieldCmd) CreateArgs() interfaces.CommandArgs { return &setDebugFieldArgs{} }

func (c *setDebugFieldCmd) Execute(args interfaces.CommandArgs) error {
	f, ok := args.(*setDebugFieldArgs)
	if !ok {
		return fmt.Errorf("invalid args type for command")
	}

	root := c.v.root
	if f.DebugMode != nil {
		root.SetDebugMode(*f.DebugMode)
	}

	root.UpdateAndNotifyView()
	root.SaveConfiguration()
	return nil
}
