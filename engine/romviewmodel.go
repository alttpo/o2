package engine

import (
	"fmt"
	"o2/interfaces"
	"o2/snes"
)

// ROMViewModel shows a session the ROM that all sessions share; Boot uploads it to the session's own SNES.
type ROMViewModel struct {
	commands map[string]interfaces.Command

	s *Session

	// public fields for JSON:
	IsLoaded bool   `json:"isLoaded"`
	Name     string `json:"name"` // original filename loaded from (no path)
	Title    string `json:"title"`
	Region   string `json:"region"`
	Version  string `json:"version"`
	// PatchedFilename is the name of the patched ROM download, including the o2 patch version; the Boot command
	// stores the ROM under this name unless Filename is set:
	PatchedFilename string `json:"patchedFilename"`
	// PatchVersion is the o2 patch version the ROM was patched with:
	PatchVersion string `json:"patchVersion"`

	// inputs:
	Folder   string `json:"folder"`   // folder to store in on device
	Filename string `json:"filename"` // filename to store on device as
}

type ROMConfiguration struct {
	Name     string `json:"name"`     // name of ROM; aka original filename - used to store/load locally at ~/.o2/roms/
	Filename string `json:"filename"` // filename to store in fxpakpro
	Folder   string `json:"folder"`   // folder to store in fxpakpro
}

func (v *ROMViewModel) Update() {
	root := v.s.root
	root.romLock.Lock()
	rom := root.rom
	v.Name = root.romName
	v.Folder = root.romFolder
	v.Filename = root.romFilename
	root.romLock.Unlock()

	v.IsLoaded = rom != nil
	if v.IsLoaded {
		v.Name = rom.Name
		v.Title = string(rom.Header.Title[:])
		v.Region = snes.RegionNames[rom.Header.DestinationCode]
		v.Version = fmt.Sprintf("1.%d", rom.Header.MaskROMVersion)
		v.PatchedFilename = rom.PatchedFilename()
		v.PatchVersion = rom.PatchVersion
	} else {
		v.PatchedFilename = ""
		v.PatchVersion = ""
		v.Title = ""
		v.Region = ""
		v.Version = ""
	}
}

func (v *ROMViewModel) CommandFor(command string) (ce interfaces.Command, err error) {
	var ok bool
	ce, ok = v.commands[command]
	if !ok {
		err = fmt.Errorf("no command '%s' found", command)
	}
	return
}

func NewROMViewModel(s *Session) *ROMViewModel {
	v := &ROMViewModel{
		s: s,
	}

	v.commands = map[string]interfaces.Command{
		"name":     &ROMNameCommand{v},
		"data":     &ROMDataCommand{v},
		"boot":     &ROMBootCommand{v},
		"setField": &ROMsetFieldCmd{v},
		// get contents of patched rom; used internally for /rom/patched.sfc download endpoint:
		"patched": &ROMGetDataCommand{v},
		// get a copy of the unpatched rom's contents; used internally for the /rom/underworld.png endpoint:
		"unpatched": &ROMGetUnpatchedCommand{v},
	}

	return v
}

// Commands:

type ROMsetFieldCmd struct{ v *ROMViewModel }
type ROMsetFieldArgs struct {
	Folder   *string `json:"folder"`
	Filename *string `json:"filename"`
}

func (c *ROMsetFieldCmd) CreateArgs() interfaces.CommandArgs { return &ROMsetFieldArgs{} }

func (c *ROMsetFieldCmd) Execute(args interfaces.CommandArgs) error {
	f, ok := args.(*ROMsetFieldArgs)
	if !ok {
		return fmt.Errorf("invalid args type for command")
	}

	root := c.v.s.root
	root.romLock.Lock()
	if f.Folder != nil {
		root.romFolder = *f.Folder
	}
	if f.Filename != nil {
		root.romFilename = *f.Filename
	}
	root.romLock.Unlock()

	root.UpdateAndNotifyView()
	root.SaveConfiguration()

	return nil
}

type ROMNameCommand struct{ v *ROMViewModel }

type ROMNameCommandArgs struct {
	Name string `json:"name"`
}

func (ce *ROMNameCommand) CreateArgs() interfaces.CommandArgs { return &ROMNameCommandArgs{} }
func (ce *ROMNameCommand) Execute(args interfaces.CommandArgs) error {
	root := ce.v.s.root
	root.romLock.Lock()
	root.romName = args.(*ROMNameCommandArgs).Name
	root.romLock.Unlock()
	return nil
}

type ROMDataCommand struct{ v *ROMViewModel }

func (ce *ROMDataCommand) CreateArgs() interfaces.CommandArgs {
	panic("this is a binary command")
}
func (ce *ROMDataCommand) Execute(args interfaces.CommandArgs) error {
	root := ce.v.s.root
	if err := root.romDataProvided(args.([]byte)); err != nil {
		return err
	}
	root.SaveConfiguration()
	return nil
}

// ROMGetDataCommand This command should only be used by the web server
type ROMGetDataCommand struct{ v *ROMViewModel }

func (ce *ROMGetDataCommand) CreateArgs() interfaces.CommandArgs { return nil }
func (ce *ROMGetDataCommand) Execute(args interfaces.CommandArgs) error {
	rom := ce.v.s.root.patchedROM()
	if rom == nil {
		return nil
	}

	p, ok := args.(**snes.ROM)
	if !ok {
		return nil
	}

	*p = rom
	return nil
}

// ROMGetUnpatchedCommand stores a copy of the loaded ROM's contents before o2 patched it in the *[]byte args points
// to, or nil if no ROM is loaded. This command should only be used by the web server.
type ROMGetUnpatchedCommand struct{ v *ROMViewModel }

func (ce *ROMGetUnpatchedCommand) CreateArgs() interfaces.CommandArgs { return nil }
func (ce *ROMGetUnpatchedCommand) Execute(args interfaces.CommandArgs) error {
	p, ok := args.(*[]byte)
	if !ok {
		return fmt.Errorf("invalid args type for command")
	}
	*p = ce.v.s.root.unpatchedROM()
	return nil
}

// ROMBootCommand uploads the patched ROM to the session's SNES and boots it.
type ROMBootCommand struct{ v *ROMViewModel }

func (ce *ROMBootCommand) CreateArgs() interfaces.CommandArgs { return nil }
func (ce *ROMBootCommand) Execute(_ interfaces.CommandArgs) (err error) {
	s := ce.v.s
	defer func() {
		if err != nil {
			s.notifyError(fmt.Sprintf("could not load the ROM on the SNES: %v", err))
		}
	}()
	root := s.root
	rom := root.patchedROM()
	if rom == nil {
		return fmt.Errorf("rom not loaded")
	}
	s.devLock.Lock()
	queue := s.dev
	s.devLock.Unlock()
	if queue == nil {
		return fmt.Errorf("SNES not connected")
	}

	rc, ok := queue.(snes.ROMControl)
	if !ok {
		return fmt.Errorf("SNES driver does not support booting ROMs")
	}

	root.romLock.Lock()
	folder, filename := root.romFolder, root.romFilename
	root.romLock.Unlock()
	if folder == "" {
		folder = "o2"
	}
	if filename == "" {
		filename = rom.PatchedFilename()
	}
	path, cmds := rc.MakeUploadROMCommands(folder, filename, rom.Contents)
	err = cmds.EnqueueTo(queue)
	if err != nil {
		return fmt.Errorf("could not upload ROM: %w", err)
	}

	err = rc.MakeBootROMCommands(path).EnqueueTo(queue)
	if err != nil {
		return fmt.Errorf("could not boot ROM: %w", err)
	}

	return nil
}
