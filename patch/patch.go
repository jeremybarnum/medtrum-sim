// Package patch wraps ESP-Sim's portable Medtrum Nano patch core (the C files
// beside this one, copied from nightscout/ESP-Sim components/medtrumpatch at
// 8232afd) for a Mac-side simulator. TEST EQUIPMENT ONLY: it delivers nothing.
package patch

/*
#cgo CFLAGS: -std=c11 -O1 -Wno-unused-function
#include <stdlib.h>
#include <string.h>
#include "medtrum.h"

static medtrum_frag_t frag_at(medtrum_frag_t *f, int i) { return f[i]; }
*/
import "C"

import (
	"fmt"
	"unsafe"
)

// Patch is one simulated pump base with its patch. Not safe for concurrent
// use: the caller holds a lock.
type Patch struct {
	p   *C.medtrum_patch_t
	req *C.medtrum_request_t
}

// New makes a base with the serial as the app's user types it (4A12D828).
func New(sn [4]byte) *Patch {
	pt := &Patch{
		p:   (*C.medtrum_patch_t)(C.calloc(1, C.sizeof_medtrum_patch_t)),
		req: (*C.medtrum_request_t)(C.calloc(1, C.sizeof_medtrum_request_t)),
	}
	C.medtrum_patch_init(pt.p, (*C.uint8_t)(unsafe.Pointer(&sn[0])))
	C.medtrum_request_init(pt.req)
	pt.p.device_type = 80
	pt.p.sw_version[0] = 12
	pt.p.sw_version[1] = 1
	pt.p.sw_version[2] = 3
	return pt
}

// Serial is the base serial as typed.
func (pt *Patch) Serial() [4]byte {
	var sn [4]byte
	for i := range sn {
		sn[i] = byte(pt.p.sn[i])
	}
	return sn
}

// AdvertBytes is the serial as the advertisement carries it: reversed.
func (pt *Patch) AdvertBytes() [4]byte {
	sn := pt.Serial()
	return [4]byte{sn[3], sn[2], sn[1], sn[0]}
}

// Model is the model the app derives from the serial ("MD0201", or "INVALID").
func Model(sn [4]byte) string {
	word := uint32(sn[0])<<24 | uint32(sn[1])<<16 | uint32(sn[2])<<8 | uint32(sn[3])
	t := uint32(C.medtrum_simple_decrypt(C.uint32_t(word)))
	switch {
	case t >= 126000000 && t < 127000000:
		return "MD0201"
	case t >= 127000000 && t < 128000000:
		return "MD5201"
	case t >= 128000000 && t < 129000000:
		return "MD8201"
	case t >= 130000000 && t < 131000000:
		return "MD0202"
	case t >= 131000000 && t < 132000000:
		return "MD5202"
	case t >= 148000000 && t < 149000000:
		return "MD8301"
	}
	return "INVALID"
}

// Feed takes one write of the WRITE characteristic. When it completes a
// request, the patch answers it: the response's fragments (for the WRITE
// characteristic's notifications) and handled=true. A request the core does
// not implement returns handled=false.
func (pt *Patch) Feed(write []byte) (command byte, frags [][]byte, complete, handled bool) {
	if len(write) == 0 {
		return 0, nil, false, false
	}
	if !bool(C.medtrum_request_feed(pt.req, (*C.uint8_t)(unsafe.Pointer(&write[0])), C.size_t(len(write)))) {
		return 0, nil, false, false
	}
	var out [C.MEDTRUM_FRAGS_MAX]C.medtrum_frag_t
	var content *C.uint8_t
	if pt.req.content_len > 0 {
		content = &pt.req.content[0]
	}
	n := C.medtrum_patch_handle(pt.p, pt.req.command, pt.req.sequence, content, pt.req.content_len,
		&out[0], C.MEDTRUM_FRAGS_MAX)
	command = byte(pt.req.command)
	if n < 0 {
		return command, nil, true, false
	}
	for i := 0; i < int(n); i++ {
		f := C.frag_at(&out[0], C.int(i))
		frags = append(frags, C.GoBytes(unsafe.Pointer(&f.data[0]), C.int(f.len)))
	}
	return command, frags, true, true
}

// ResetSession forgets a half-received request and the authentication, as a
// dropped link does.
func (pt *Patch) ResetSession() {
	C.medtrum_request_init(pt.req)
	pt.p.authenticated = false
}

// Notification is the READ characteristic's status notification now.
func (pt *Patch) Notification() []byte {
	var buf [C.MEDTRUM_STATUS_MAX]C.uint8_t
	n := C.medtrum_patch_notification(pt.p, &buf[0], C.size_t(len(buf)))
	return C.GoBytes(unsafe.Pointer(&buf[0]), C.int(n))
}

// Tick advances the patch's clock and delivery to the wall-clock time nowMs.
//
// The core counts whole seconds since its last tick and moves its mark on every call, so a call
// under a second after the last one would lose that part of a second. On whole seconds a call in
// the same second changes nothing.
func (pt *Patch) Tick(nowMs int64) { C.medtrum_patch_tick(pt.p, C.int64_t(nowMs-nowMs%1000)) }

func (pt *Patch) SetState(s byte)          { C.medtrum_patch_set_state(pt.p, C.uint8_t(s)) }
func (pt *Patch) SetReservoir(pulses int)  { C.medtrum_patch_set_reservoir(pt.p, C.uint16_t(pulses)) }
func (pt *Patch) SetBattery(raw uint32)    { C.medtrum_patch_set_battery(pt.p, C.uint32_t(raw)) }
func (pt *Patch) SetFault(state byte)      { C.medtrum_patch_set_fault(pt.p, C.uint8_t(state)) }
func (pt *Patch) SetAlarmFlags(f uint16)   { C.medtrum_patch_set_alarm(pt.p, C.uint16_t(f)) }
func (pt *Patch) SetPatchID(id [4]byte)    { C.medtrum_patch_set_patch_id(pt.p, (*C.uint8_t)(unsafe.Pointer(&id[0]))) }
func (pt *Patch) Authenticated() bool      { return bool(pt.p.authenticated) }
func (pt *Patch) Subscribed() bool         { return bool(pt.p.subscribed) }

// PatchID is the active patch's id (0 when none).
func (pt *Patch) PatchID() uint16 {
	return uint16(pt.p.delivery.patch_id[0]) | uint16(pt.p.delivery.patch_id[1])<<8
}

// Status is what the control API shows.
type Status struct {
	Serial         string  `json:"serial"`
	Model          string  `json:"model"`
	State          int     `json:"state"`
	StateName      string  `json:"stateName"`
	PatchID        int     `json:"patchId"`
	ReservoirU     float64 `json:"reservoirU"`
	ScheduledUh    float64 `json:"scheduledUh"`
	TempUh         float64 `json:"tempUh"`
	TempEnd        uint32  `json:"tempEnd"`
	BolusActive    bool    `json:"bolusActive"`
	BolusTotalU    float64 `json:"bolusTotalU"`
	BolusDelivered float64 `json:"bolusDeliveredU"`
	PatchTime      uint32  `json:"patchTime"`
	PatchAgeS      uint32  `json:"patchAgeS"`
	Authenticated  bool    `json:"authenticated"`
	Subscribed     bool    `json:"subscribed"`
	LogNewest      int     `json:"logNewest"`
	ReadsTotal     int     `json:"readsTotal"`
}

var stateNames = map[int]string{0: "none", 1: "idle", 2: "filled", 3: "priming", 4: "primed", 5: "ejecting",
	6: "ejected", 32: "active", 33: "activeAlt", 64: "lowBgSuspended", 65: "lowBgSuspended2", 66: "autoSuspended",
	67: "hourlyMaxSuspended", 68: "dailyMaxSuspended", 69: "suspended", 70: "paused", 96: "occlusion", 97: "expired",
	98: "reservoirEmpty", 99: "patchFault", 100: "patchFault2", 101: "baseFault", 102: "batteryOut",
	103: "noCalibration", 128: "stopped"}

func (pt *Patch) Status() Status {
	st, d := pt.p.status, pt.p.delivery
	sn := pt.Serial()
	return Status{
		Serial:         fmt.Sprintf("%02X%02X%02X%02X", sn[0], sn[1], sn[2], sn[3]),
		Model:          Model(sn),
		State:          int(st.state),
		StateName:      stateNames[int(st.state)],
		PatchID:        int(pt.PatchID()),
		ReservoirU:     float64(st.reservoir) * 0.05,
		ScheduledUh:    float64(d.scheduled_rate) * 0.05,
		TempUh:         float64(d.temp_rate) * 0.05,
		TempEnd:        uint32(d.temp_end),
		BolusActive:    bool(d.bolus_active),
		BolusTotalU:    float64(d.bolus_total) * 0.05,
		BolusDelivered: float64(st.bolus_delivered) * 0.05,
		PatchTime:      uint32(d.patch_time),
		PatchAgeS:      uint32(st.patch_age),
		Authenticated:  bool(pt.p.authenticated),
		Subscribed:     bool(pt.p.subscribed),
		LogNewest:      int(C.medtrum_log_newest(pt.p)),
		ReadsTotal:     int(pt.p.reads.total),
	}
}

// Snapshot is the whole patch as bytes, for this binary's own state file.
// The record log's built-in ring is inside the struct, so it survives too.
func (pt *Patch) Snapshot() []byte {
	return C.GoBytes(unsafe.Pointer(pt.p), C.sizeof_medtrum_patch_t)
}

// Restore loads a Snapshot made by the same build.
func (pt *Patch) Restore(b []byte) error {
	if len(b) != int(C.sizeof_medtrum_patch_t) {
		return fmt.Errorf("saved patch is %d bytes, this build keeps %d", len(b), int(C.sizeof_medtrum_patch_t))
	}
	C.memcpy(unsafe.Pointer(pt.p), unsafe.Pointer(&b[0]), C.sizeof_medtrum_patch_t)
	C.medtrum_request_init(pt.req)
	pt.p.authenticated = false
	return nil
}

// EncodeRequest frames a request as the app does (for tests).
func EncodeRequest(command, sequence byte, content []byte) [][]byte {
	var out [C.MEDTRUM_FRAGS_MAX]C.medtrum_frag_t
	var cp *C.uint8_t
	if len(content) > 0 {
		cp = (*C.uint8_t)(unsafe.Pointer(&content[0]))
	}
	n := C.medtrum_encode(C.uint8_t(command), C.uint8_t(sequence), cp, C.size_t(len(content)), &out[0], C.MEDTRUM_FRAGS_MAX)
	var frags [][]byte
	for i := 0; i < int(n); i++ {
		f := C.frag_at(&out[0], C.int(i))
		frags = append(frags, C.GoBytes(unsafe.Pointer(&f.data[0]), C.int(f.len)))
	}
	return frags
}

// GenKey is the authorization key for a serial, reversed as AuthorizePacket does.
func GenKey(sn [4]byte) []byte {
	rev := [4]byte{sn[3], sn[2], sn[1], sn[0]}
	var key [4]byte
	C.medtrum_gen_key((*C.uint8_t)(unsafe.Pointer(&rev[0])), (*C.uint8_t)(unsafe.Pointer(&key[0])))
	return key[:]
}
