//go:build linux
// +build linux

package main

import (
	"fmt"
	"log"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/paypal/gatt"
	"github.com/paypal/gatt/linux/cmd"
)

// bleRadio serves the base on a Linux Bluetooth adapter (a Raspberry Pi), for
// a real phone or watch. It is libre3sim's adapter transport with the Medtrum
// base's GATT table and advertising.
//
// The advertisement is ESP-Sim's, which its authors say a real base sends:
// the name "MT" and Medtrum's manufacturer data in the advertising packet,
// the name again in the scan response, every 152.5 ms.
//
// The adapter is opened for one connection, so the controller stops
// advertising while a link is up and a second central cannot connect. Whether
// a real base admits a second central is not known.
//
// The base takes a random static address made from its serial, not the
// adapter's own: a phone that knew the adapter as another emulator (the pod
// emulator runs on the same dongle) sees a different device.
type bleRadio struct {
	ev     radioEvents
	device gatt.Device
	advert *gatt.AdvPacket
	label  string // name, address and manufacturer data, for the log

	// What the radio hands the base, in the order it happened.
	events chan func()

	mu        sync.Mutex
	central   gatt.Central
	notifiers map[string]gatt.Notifier // by characteristic UUID
	hungUp    bool                     // the base ended this link
	clipped   bool                     // a push longer than the link carries was logged

	pushedStatus   int
	pushedResponse int
}

const (
	advertisingInterval = 152500 * time.Microsecond
	subscribePoll       = 200 * time.Millisecond
)

func newBLERadio(ev radioEvents, serial [4]byte) (radio, error) {
	interval := uint16(advertisingInterval / (625 * time.Microsecond))
	d, err := gatt.NewDevice(
		gatt.LnxMaxConnections(1),
		gatt.LnxDeviceID(adapterID(), true),
		gatt.LnxSetAdvertisingParameters(&cmd.LESetAdvertisingParameters{
			AdvertisingIntervalMin: interval,
			AdvertisingIntervalMax: interval,
			AdvertisingType:        0x00, // connectable undirected
			OwnAddressType:         0x01, // random
			AdvertisingChannelMap:  0x7,
		}),
	)
	if err != nil {
		return nil, err
	}
	// Display order; the HCI command's marshalling reverses it. The top two
	// bits of the first byte mark a random static address.
	addr := [6]byte{0xC6, 0x4D, serial[0], serial[1], serial[2], serial[3]}
	if err := d.Option(gatt.LnxSendHCIRawCommand(&cmd.LESetRandomAddress{RandomAddress: addr}, nil)); err != nil {
		return nil, err
	}
	name, mfg := ev.advert()
	rsp := (&gatt.AdvPacket{}).AppendName(name)
	if err := d.Option(gatt.LnxSetScanResponseData(&cmd.LESetScanResponseData{
		ScanResponseDataLength: uint8(rsp.Len()), ScanResponseData: rsp.Bytes()})); err != nil {
		return nil, err
	}

	r := &bleRadio{ev: ev, device: d, events: make(chan func(), 256), notifiers: map[string]gatt.Notifier{}}
	go func() {
		for f := range r.events {
			f()
		}
	}()
	d.Handle(
		gatt.CentralConnected(r.connected),
		gatt.CentralDisconnected(r.disconnected),
	)
	ready := make(chan struct{})
	err = d.Init(func(d gatt.Device, s gatt.State) {
		log.Printf("radio: adapter %s", s)
		if s == gatt.StatePoweredOn {
			r.addServices(name)
			close(ready)
		}
	})
	if err != nil {
		return nil, err
	}
	<-ready

	if len(mfg) < 2 {
		return nil, fmt.Errorf("manufacturer data %x: too short", mfg)
	}
	r.advert = &gatt.AdvPacket{}
	r.advert.AppendFlags(0x06) // general discoverable, no classic Bluetooth
	r.advert.AppendName(name)
	r.advert.AppendManufacturerData(uint16(mfg[0])|uint16(mfg[1])<<8, mfg[2:])
	r.label = fmt.Sprintf("%s at %02X:%02X:%02X:%02X:%02X:%02X, manufacturer data %x",
		name, addr[0], addr[1], addr[2], addr[3], addr[4], addr[5], mfg)
	return r, nil
}

// start begins advertising. It is apart from newBLERadio so that the base has
// its radio before a phone can connect.
func (r *bleRadio) start() error {
	if err := r.device.Advertise(r.advert); err != nil {
		return err
	}
	log.Printf("radio: advertising on a Bluetooth adapter as %s", r.label)
	return nil
}

func (r *bleRadio) addServices(name string) {
	gap := gatt.NewService(gatt.UUID16(0x1800))
	gap.AddCharacteristic(gatt.UUID16(0x2A00)).SetValue([]byte(name))
	gap.AddCharacteristic(gatt.UUID16(0x2A01)).SetValue([]byte{0, 0})

	s := gatt.NewService(gatt.MustParseUUID(serviceUUID))
	// READ: the patch's status, pushed. A read of it gives nothing.
	read := s.AddCharacteristic(gatt.MustParseUUID(readUUID))
	read.HandleReadFunc(func(rsp gatt.ResponseWriter, req *gatt.ReadRequest) {})
	read.HandleNotifyFunc(func(req gatt.Request, n gatt.Notifier) { r.subscription(req.Central, readUUID, n) })
	// WRITE: the app's requests in, the patch's answers pushed back.
	write := s.AddCharacteristic(gatt.MustParseUUID(writeUUID))
	write.HandleWriteFunc(func(req gatt.Request, data []byte) byte {
		if !r.current(req.Central) {
			return 0
		}
		frame := append([]byte(nil), data...)
		r.events <- func() { r.ev.written(frame) }
		return 0
	})
	write.HandleNotifyFunc(func(req gatt.Request, n gatt.Notifier) { r.subscription(req.Central, writeUUID, n) })

	for _, svc := range []*gatt.Service{gap, s} {
		if err := r.device.AddService(svc); err != nil {
			log.Fatalf("radio: adding service %s: %v", svc.UUID(), err)
		}
	}
}

func (r *bleRadio) current(c gatt.Central) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.central != nil && r.central == c
}

func (r *bleRadio) connected(c gatt.Central) {
	addr := strings.ToUpper(c.ID())
	r.mu.Lock()
	if r.central != nil {
		r.mu.Unlock()
		log.Printf("radio: %s connected while another link is up; dropping it", addr)
		c.Close()
		return
	}
	r.central = c
	r.notifiers = map[string]gatt.Notifier{}
	r.hungUp = false
	r.clipped = false
	r.mu.Unlock()
	log.Printf("radio: ** connected: %s", addr)
	r.events <- func() { r.ev.connected(addr) }
}

func (r *bleRadio) disconnected(c gatt.Central) {
	r.mu.Lock()
	if r.central != c {
		r.mu.Unlock()
		return
	}
	// The adapter library does not pass on why a link ended: the app letting
	// go and the phone walking out of range look the same here.
	by := "app or range"
	if r.hungUp {
		by = "base"
	}
	r.central = nil
	r.notifiers = map[string]gatt.Notifier{}
	r.mu.Unlock()
	log.Printf("radio: ** disconnected by the %s", by)
	r.events <- func() { r.ev.disconnected(by) }
}

// subscription runs for the life of one subscription: the adapter library
// starts it when the central turns notifications on and has no call for the
// central turning them off, so watch the notifier for that.
func (r *bleRadio) subscription(c gatt.Central, uuid string, n gatt.Notifier) {
	r.mu.Lock()
	if r.central != c {
		r.mu.Unlock()
		return
	}
	r.notifiers[uuid] = n
	r.mu.Unlock()
	which := "status"
	if uuid == writeUUID {
		which = "answers"
	}
	log.Printf("radio: notifications on for %s, link MTU %d", which, c.MTU())
	for !n.Done() && r.current(c) {
		time.Sleep(subscribePoll)
	}
	r.mu.Lock()
	if r.notifiers[uuid] == n {
		delete(r.notifiers, uuid)
	}
	r.mu.Unlock()
}

func (r *bleRadio) notify(uuid string, value []byte) bool {
	r.mu.Lock()
	c, n := r.central, r.notifiers[uuid]
	r.mu.Unlock()
	if c == nil || n == nil || n.Done() {
		return false
	}
	// The library cuts a push to what the link carries. The patch's answers
	// are 20 bytes or less; its status can be longer than the 20 a link
	// starts with, until the phone has raised the MTU (iOS does at once).
	if room := c.MTU() - 3; len(value) > room {
		r.mu.Lock()
		first := !r.clipped
		r.clipped = true
		r.mu.Unlock()
		if first {
			log.Printf("radio: a %d-byte push on a link that carries %d: the app gets it cut short", len(value), room)
		}
	}
	if _, err := n.Write(value); err != nil {
		log.Printf("radio: push: %v", err)
		return false
	}
	r.mu.Lock()
	if uuid == readUUID {
		r.pushedStatus++
	} else {
		r.pushedResponse++
	}
	r.mu.Unlock()
	return true
}

func (r *bleRadio) notifyResponse(frag []byte) bool  { return r.notify(writeUUID, frag) }
func (r *bleRadio) notifyStatus(payload []byte) bool { return r.notify(readUUID, payload) }

func (r *bleRadio) isConnected() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.central != nil
}

func (r *bleRadio) counts() (status, response int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.pushedStatus, r.pushedResponse
}

// hangUp is the base ending the link.
func (r *bleRadio) hangUp() {
	r.mu.Lock()
	c := r.central
	if c != nil {
		r.hungUp = true
	}
	r.mu.Unlock()
	if c != nil {
		c.Close()
	}
}

// adapterID is the HCI index in MEDTRUMSIM_HCI, or -1 for the first free
// adapter. Pin it when another emulator shares the machine: the first-free
// search resets an adapter that is already up, which can be the other
// emulator's.
func adapterID() int {
	if n, err := strconv.Atoi(os.Getenv("MEDTRUMSIM_HCI")); err == nil {
		return n
	}
	return -1
}
