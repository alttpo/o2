package engine

import (
	"fmt"
	"log"
	"o2/interfaces"
	"o2/snes"
	"o2/util"
	"sync"
	"time"
)

// DeviceDetector detects the devices of every SNES driver for all sessions.
type DeviceDetector struct {
	root *Root

	lock    sync.Mutex
	drivers []*detectedDriver
}

// detectedDriver is a driver and the devices it detected last, marshaled for the view.
type detectedDriver struct {
	namedDriver snes.NamedDriver
	devices     []snes.DeviceDescriptor
}

func NewDeviceDetector(root *Root) *DeviceDetector {
	return &DeviceDetector{root: root}
}

// Init detects the devices once and then every 2 seconds, as long as a session isn't connected to a SNES.
func (d *DeviceDetector) Init() {
	d.lock.Lock()
	for _, dv := range snes.Drivers() {
		d.drivers = append(d.drivers, &detectedDriver{namedDriver: dv, devices: detect(dv)})
	}
	d.lock.Unlock()

	// background goroutine to auto-detect new devices every 2 seconds:
	go func() {
		defer func() {
			if r := recover(); r != nil {
				util.LogPanic(r)
			}
		}()

		for range time.NewTicker(time.Second * 2).C {
			// no need to detect while every session is connected:
			if d.allConnected() {
				continue
			}

			if d.Detect() {
				for _, s := range d.root.Sessions() {
					s.snesViewModel.Update()
					s.snesViewModel.MarkDirty()
				}
			}
		}
	}()
}

func (d *DeviceDetector) allConnected() bool {
	for _, s := range d.root.Sessions() {
		if !s.IsConnected() {
			return false
		}
	}
	return true
}

// detect returns the devices a driver detects, marshaled for the view.
func detect(dv snes.NamedDriver) []snes.DeviceDescriptor {
	devices, err := dv.Driver.Detect()
	if err != nil {
		log.Printf("devices: detect[%s]: %v\n", dv.Name, err)
		return make([]snes.DeviceDescriptor, 0)
	}
	for i, dev := range devices {
		devices[i] = snes.MarshalDeviceDescriptor(dev)
	}
	return devices
}

// Detect detects the devices of every driver again and reports whether any changed.
func (d *DeviceDetector) Detect() bool {
	d.lock.Lock()
	drivers := append([]*detectedDriver(nil), d.drivers...)
	d.lock.Unlock()

	changed := false
	for _, dd := range drivers {
		devices := detect(dd.namedDriver)

		d.lock.Lock()
		replace := len(dd.devices) != len(devices)
		for i := 0; !replace && i < len(devices); i++ {
			replace = devices[i].GetId() != dd.devices[i].GetId()
		}
		if replace {
			// swap out the array:
			dd.devices = devices
			changed = true
		}
		d.lock.Unlock()
	}
	return changed
}

// Drivers returns each driver with the devices it detected last.
func (d *DeviceDetector) Drivers() []detectedDriver {
	d.lock.Lock()
	defer d.lock.Unlock()
	list := make([]detectedDriver, len(d.drivers))
	for i, dd := range d.drivers {
		list[i] = *dd
	}
	return list
}

// SessionsViewModel lists the sessions, i.e. the local players, and adds and removes them.
type SessionsViewModel struct {
	root *Root

	commands map[string]interfaces.Command

	Sessions []SessionInfo `json:"sessions"`
}

type SessionInfo struct {
	// the session's id, as in its view names "p/<id>/...":
	ID string `json:"id"`
}

func NewSessionsViewModel(root *Root) *SessionsViewModel {
	v := &SessionsViewModel{root: root, Sessions: []SessionInfo{}}
	v.commands = map[string]interfaces.Command{
		"add":    &addSessionCmd{v},
		"remove": &removeSessionCmd{v},
	}
	return v
}

func (v *SessionsViewModel) Update() {
	sessions := v.root.Sessions()
	list := make([]SessionInfo, len(sessions))
	for i, s := range sessions {
		list[i] = SessionInfo{ID: s.id}
	}
	v.Sessions = list
}

func (v *SessionsViewModel) CommandFor(command string) (ce interfaces.Command, err error) {
	var ok bool
	ce, ok = v.commands[command]
	if !ok {
		err = fmt.Errorf("no command '%s' found", command)
	}
	return
}

type addSessionCmd struct{ v *SessionsViewModel }

func (c *addSessionCmd) CreateArgs() interfaces.CommandArgs { return nil }
func (c *addSessionCmd) Execute(_ interfaces.CommandArgs) error {
	c.v.root.AddSession()
	return nil
}

type removeSessionCmd struct{ v *SessionsViewModel }
type removeSessionArgs struct {
	ID string `json:"id"`
}

func (c *removeSessionCmd) CreateArgs() interfaces.CommandArgs { return &removeSessionArgs{} }
func (c *removeSessionCmd) Execute(args interfaces.CommandArgs) error {
	return c.v.root.RemoveSession(args.(*removeSessionArgs).ID)
}
