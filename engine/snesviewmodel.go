package engine

import (
	"encoding/json"
	"fmt"
	"o2/interfaces"
	"o2/snes"
)

// Must be JSON serializable
type SNESViewModel struct {
	commands map[string]interfaces.Command

	c       *Session
	isClean bool

	Drivers     []*DriverViewModel `json:"drivers"`
	IsConnected bool               `json:"isConnected"`
}

type DriverViewModel struct {
	namedDriver snes.NamedDriver
	devices     []snes.DeviceDescriptor

	Name string `json:"name"`

	DisplayName        string `json:"displayName"`
	DisplayDescription string `json:"displayDescription"`
	DisplayOrder       int    `json:"displayOrder"`

	Devices        []snes.DeviceDescriptor `json:"devices"`
	SelectedDevice string                  `json:"selectedDevice"`
	// the id of the player using each of Devices that another player is connected to, by device id:
	DevicesInUse map[string]string `json:"devicesInUse"`

	IsConnected bool `json:"isConnected"`
}

type SNESConfiguration struct {
	Driver string `json:"driver"`
	Device string `json:"device"`
}

func (v *SNESViewModel) LoadConfiguration(config *SNESConfiguration) {
	if config == nil {
		v.c.logf("snesviewmodel: loadConfiguration: no config\n")
		return
	}

	// the devices have been detected already:
	dvm := v.FindNamedDriver(config.Driver)
	if dvm == nil {
		v.c.logf("snesviewmodel: loadConfiguration: driver '%s' not found\n", config.Driver)
		return
	}

	var device snes.DeviceDescriptor
	for _, dv := range dvm.Devices {
		if dv.GetId() == config.Device {
			device = dv
			break
		}
	}
	if device == nil {
		// the device may have been saved under an id from a previous driver implementation:
		for _, dv := range dvm.Devices {
			if legacy, ok := dv.(snes.LegacyDeviceIds); ok && legacy.MatchesId(config.Device) {
				v.c.logf("snesviewmodel: loadConfiguration: driver '%s' device '%s' matched as '%s'\n", config.Driver, config.Device, dv.GetId())
				device = dv
				break
			}
		}
	}
	if device == nil {
		v.c.logf("snesviewmodel: loadConfiguration: driver '%s' device '%s' not found\n", config.Driver, config.Device)
		return
	}

	// connect to driver and device:
	dvm.SelectedDevice = device.GetId()
	v.c.SNESConnected(snes.NamedDriverDevicePair{
		NamedDriver: dvm.namedDriver,
		Device:      device,
	})
}

func (v *SNESViewModel) SaveConfiguration(config *SNESConfiguration) {
	if config == nil {
		v.c.logf("snesviewmodel: saveConfiguration: no config\n")
		return
	}

	// the device the session is connected to, rather than the view model's fields, which other goroutines update:
	config.Driver, config.Device, _ = v.c.connectedDevice()
}

func NewSNESViewModel(c *Session) *SNESViewModel {
	v := &SNESViewModel{c: c}
	// sessions are created once the devices are detected:
	v.drivers()

	// supported commands:
	v.commands = map[string]interfaces.Command{
		"connect":    &ConnectCommandExecutor{v},
		"disconnect": &DisconnectCommandExecutor{v},
	}

	return v
}

func (v *SNESViewModel) IsDirty() bool {
	return !v.isClean
}

func (v *SNESViewModel) ClearDirty() {
	v.isClean = true
}

func (v *SNESViewModel) MarkDirty() {
	v.isClean = false
	v.c.NotifyViewOf("snes", v)
}

// drivers creates the view model of each driver the first time it's needed, since the session is created after the
// devices were detected.
func (v *SNESViewModel) drivers() []*DriverViewModel {
	if v.Drivers != nil {
		return v.Drivers
	}

	dds := v.c.root.devices.Drivers()
	v.Drivers = make([]*DriverViewModel, len(dds))
	for i, dd := range dds {
		dv := dd.namedDriver
		dvm := &DriverViewModel{
			namedDriver:  dv,
			devices:      dd.devices,
			Devices:      dd.devices,
			DevicesInUse: map[string]string{},
		}
		v.Drivers[i] = dvm

		dvm.Name = dv.Name
		if descriptor, ok := dv.Driver.(snes.DriverDescriptor); ok {
			dvm.DisplayOrder = descriptor.DisplayOrder()
			dvm.DisplayName = descriptor.DisplayName()
			dvm.DisplayDescription = descriptor.DisplayDescription()
		} else {
			dvm.DisplayOrder = 0
			dvm.DisplayName = dv.Name
			dvm.DisplayDescription = dv.Name + " driver"
		}

		dvm.SelectedDevice = ""
		dvm.IsConnected = false
	}
	return v.Drivers
}

func (v *SNESViewModel) Update() {
	drivers := v.drivers()
	dds := v.c.root.devices.Drivers()
	sessions := v.c.root.Sessions()

	v.IsConnected = v.c.IsConnected()
	for i, dvm := range drivers {
		if i < len(dds) {
			dvm.devices = dds[i].devices
			dvm.Devices = dds[i].devices
		}

		// the devices other players are connected to:
		inUse := map[string]string{}
		for _, o := range sessions {
			if o == v.c {
				continue
			}
			if d, id, ok := o.connectedDevice(); ok && d == dvm.Name {
				inUse[id] = o.id
			}
		}
		dvm.DevicesInUse = inUse

		dvm.IsConnected = v.c.IsConnectedToDriver(dvm.namedDriver)
		if !dvm.IsConnected {
			dvm.SelectedDevice = ""
		}
	}

	v.isClean = false
}

// Commands:
func (v *SNESViewModel) CommandFor(command string) (ce interfaces.Command, err error) {
	var ok bool
	ce, ok = v.commands[command]
	if !ok {
		err = fmt.Errorf("no command '%s' found", command)
	}
	return
}

type ConnectCommandExecutor struct{ v *SNESViewModel }
type ConnectCommandArgs struct {
	Driver string          `json:"driver"`
	Device json.RawMessage `json:"device"`
}

func (c *ConnectCommandExecutor) CreateArgs() interfaces.CommandArgs { return &ConnectCommandArgs{} }
func (c *ConnectCommandExecutor) Execute(args interfaces.CommandArgs) error {
	return c.v.Connect(args.(*ConnectCommandArgs))
}

func (v *SNESViewModel) Connect(args *ConnectCommandArgs) error {
	driverName := args.Driver

	dvm := v.FindNamedDriver(driverName)
	if dvm == nil {
		return fmt.Errorf("snes driver not found by name '%s'", driverName)
	}

	// unmarshal the json:
	device := dvm.namedDriver.Driver.Empty()
	err := json.Unmarshal(args.Device, device)
	if err != nil {
		return fmt.Errorf("snes could not unmarshal device json: %w", err)
	}

	dvm.SelectedDevice = device.GetId()

	v.c.SNESConnected(snes.NamedDriverDevicePair{
		NamedDriver: dvm.namedDriver,
		Device:      device,
	})

	return nil
}

func (v *SNESViewModel) FindNamedDriver(driverName string) *DriverViewModel {
	for _, dvm := range v.drivers() {
		if driverName == dvm.Name {
			return dvm
		}
	}
	return nil
}

type DisconnectCommandExecutor struct{ v *SNESViewModel }

func (c *DisconnectCommandExecutor) CreateArgs() interfaces.CommandArgs { return nil }
func (c *DisconnectCommandExecutor) Execute(_ interfaces.CommandArgs) error {
	return c.v.Disconnect()
}

func (v *SNESViewModel) Disconnect() error {
	v.c.SNESDisconnect()

	return nil
}
