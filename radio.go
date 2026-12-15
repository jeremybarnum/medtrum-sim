package main

import (
	"bufio"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"os"
	"strings"
	"sync"
	"time"
)

// The Medtrum base's GATT table: one service with two characteristics. The
// app writes requests to WRITE; responses come back as notifications on WRITE,
// and the patch's status as notifications on READ.
const (
	serviceUUID = "669A9001-0008-968F-E311-6050405558B3"
	readUUID    = "669A9120-0008-968F-E311-6050405558B3"
	writeUUID   = "669A9101-0008-968F-E311-6050405558B3"

	propRead            = 0x02
	propWriteNoResponse = 0x04
	propWrite           = 0x08
	propNotify          = 0x10
)

// radioEvents is what the radio hands the base.
type radioEvents interface {
	connected(app string)
	disconnected(by string)
	written(data []byte)
	advert() (name string, manufacturer []byte)
}

// radio is what the base asks of its radio: the Simulator's stand-in
// (simRadio) or a Bluetooth adapter (bleRadio).
type radio interface {
	notifyResponse(frag []byte) bool
	notifyStatus(payload []byte) bool
	isConnected() bool
	counts() (status, response int)
	hangUp()
}

// simRadio serves the base to an app in the iOS Simulator through ImpossiBLE:
// newline-delimited JSON on a Unix socket, the provider's end, behind
// sportmode-sim's impossible-mux. Adapted from jeremybarnum/pod's
// pkg/bluetooth/impossible.go. One client at a time, as ImpossiBLE's own app.
type simRadio struct {
	ev radioEvents
	id string // the peripheral identifier the app sees

	mu        sync.Mutex
	client    *simClient
	scanning  bool
	connected bool
	notifying map[string]bool // characteristic ids
	delayed   *time.Timer

	// What the app was sent, for the counts the watch's Bluetooth limits care about.
	pushedStatus   int
	pushedResponse int
}

type simClient struct {
	conn   net.Conn
	bundle string
	mu     sync.Mutex
	closed bool
}

func (c *simClient) send(msg map[string]interface{}) {
	b, err := json.Marshal(msg)
	if err != nil {
		log.Printf("radio: encoding %v: %v", msg["type"], err)
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return
	}
	c.conn.SetWriteDeadline(time.Now().Add(2 * time.Second))
	if _, err := c.conn.Write(append(b, '\n')); err != nil {
		log.Printf("radio: send %v: %v", msg["type"], err)
	}
}

func (c *simClient) close() {
	c.mu.Lock()
	c.closed = true
	c.mu.Unlock()
	c.conn.Close()
}

func newSimRadio(ev radioEvents, path, id string) (radio, error) {
	if c, err := net.Dial("unix", path); err == nil {
		c.Close()
		return nil, fmt.Errorf("%s is served by another provider; stop it first", path)
	}
	os.Remove(path)
	l, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	r := &simRadio{ev: ev, id: id, notifying: map[string]bool{}}
	log.Printf("radio: serving the iOS Simulator on %s as peripheral %s", path, id)
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				log.Fatalf("radio: accept: %v", err)
			}
			go r.serve(&simClient{conn: conn})
		}
	}()
	return r, nil
}

func (r *simRadio) serve(c *simClient) {
	sc := bufio.NewScanner(c.conn)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for sc.Scan() {
		var msg map[string]interface{}
		if err := json.Unmarshal(sc.Bytes(), &msg); err != nil {
			log.Printf("radio: bad message: %v", err)
			continue
		}
		r.handle(c, msg)
	}
	r.dropClient(c)
}

func (r *simRadio) dropClient(c *simClient) {
	r.mu.Lock()
	was := false
	if r.client == c {
		r.client = nil
		r.scanning = false
		if r.delayed != nil {
			r.delayed.Stop()
			r.delayed = nil
		}
		was = r.connected
		r.connected = false
	}
	r.mu.Unlock()
	if was {
		log.Printf("radio: %s went away", c.bundle)
		r.ev.disconnected("app went away")
	}
	c.close()
}

func str(msg map[string]interface{}, key string) string {
	s, _ := msg[key].(string)
	return s
}

func (r *simRadio) current(c *simClient) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.client == c
}

func (r *simRadio) serviceID() string      { return r.id + ":" + serviceUUID }
func (r *simRadio) charID(u string) string { return r.serviceID() + ":" + u }

func (r *simRadio) connect(c *simClient) {
	r.mu.Lock()
	if r.client != c {
		r.mu.Unlock()
		return
	}
	r.delayed = nil
	already := r.connected
	if !already {
		r.connected = true
		r.notifying = map[string]bool{}
	}
	r.mu.Unlock()
	if !already {
		log.Printf("radio: ** connected: %s", c.bundle)
		r.ev.connected(c.bundle)
	}
	c.send(map[string]interface{}{"type": "didConnect", "id": r.id})
}

func (r *simRadio) handle(c *simClient, msg map[string]interface{}) {
	t := str(msg, "type")
	if t == "hello" {
		c.bundle = str(msg, "bundleId")
		log.Printf("radio: %s (ImpossiBLE %s, pid %v) attached", c.bundle, str(msg, "clientVersion"), msg["pid"])
		r.mu.Lock()
		old := r.client
		r.client = c
		r.mu.Unlock()
		if old != nil {
			old.send(map[string]interface{}{"type": "connectionRejected", "code": "clientBusy",
				"message": "another app connected to the Medtrum simulator"})
			r.dropClient(old)
		}
		return
	}
	if !r.current(c) {
		return
	}
	id := str(msg, "id")
	switch t {
	case "scan":
		r.mu.Lock()
		r.scanning = true
		r.mu.Unlock()
		r.discovered()
	case "stopScan":
		r.mu.Lock()
		r.scanning = false
		r.mu.Unlock()
	case "connect":
		if id != r.id {
			c.send(map[string]interface{}{"type": "didFailConnect", "id": id, "error": "unknown peripheral"})
			return
		}
		options, _ := msg["options"].(map[string]interface{})
		seconds, _ := options["kCBConnectOptionStartDelay"].(float64)
		r.mu.Lock()
		if r.delayed != nil {
			r.delayed.Stop()
			r.delayed = nil
		}
		if seconds > 0 && !r.connected {
			log.Printf("radio: holding the app's connect for its %.0f s start delay", seconds)
			r.delayed = time.AfterFunc(time.Duration(seconds*float64(time.Second)), func() { r.connect(c) })
			r.mu.Unlock()
			return
		}
		r.mu.Unlock()
		r.connect(c)
	case "cancel":
		r.mu.Lock()
		if r.delayed != nil {
			r.delayed.Stop()
			r.delayed = nil
		}
		r.mu.Unlock()
		r.disconnect(c, "app")
	case "discoverServices":
		c.send(map[string]interface{}{"type": "didDiscoverServices", "id": id, "error": "",
			"services": []map[string]interface{}{{"id": r.serviceID(), "uuid": serviceUUID, "primary": true}}})
	case "discoverCharacteristics":
		serviceID := str(msg, "serviceId")
		chars := []map[string]interface{}{}
		if serviceID == r.serviceID() {
			chars = append(chars,
				map[string]interface{}{"id": r.charID(readUUID), "uuid": readUUID, "properties": propRead | propNotify},
				map[string]interface{}{"id": r.charID(writeUUID), "uuid": writeUUID,
					"properties": propWrite | propWriteNoResponse | propNotify})
		}
		c.send(map[string]interface{}{"type": "didDiscoverCharacteristics", "id": id,
			"serviceId": serviceID, "characteristics": chars, "error": ""})
	case "discoverDescriptors":
		c.send(map[string]interface{}{"type": "didDiscoverDescriptors", "id": id,
			"characteristicId": str(msg, "characteristicId"), "descriptors": []interface{}{}, "error": ""})
	case "discoverIncludedServices":
		c.send(map[string]interface{}{"type": "didDiscoverIncludedServices", "id": id,
			"serviceId": str(msg, "serviceId"), "includedServices": []interface{}{}, "error": ""})
	case "read":
		c.send(map[string]interface{}{"type": "didUpdateValue", "id": id,
			"characteristicId": str(msg, "characteristicId"), "value": "", "error": ""})
	case "write":
		r.write(c, msg)
	case "setNotify":
		r.setNotify(c, msg)
	case "readRSSI":
		c.send(map[string]interface{}{"type": "didReadRSSI", "id": id, "rssi": -60, "error": ""})
	case "registerForConnectionEvents", "clearMockConfiguration":
	case "setMockConfiguration":
		c.send(map[string]interface{}{"type": "didSetMockConfiguration", "ok": false,
			"error": "the Medtrum simulator serves its own base and takes no mock configuration"})
	case "openL2CAP":
		c.send(map[string]interface{}{"type": "didOpenL2CAP", "id": id, "channelId": "", "psm": msg["psm"],
			"error": "the base has no L2CAP channels"})
	}
}

// discovered reports the advertisement to a scanning app while the base has
// no connection: the name "MT" and Medtrum's manufacturer data.
func (r *simRadio) discovered() {
	r.mu.Lock()
	c, scanning, connected := r.client, r.scanning, r.connected
	r.mu.Unlock()
	if c == nil || !scanning || connected {
		return
	}
	name, mfg := r.ev.advert()
	c.send(map[string]interface{}{"type": "didDiscover", "id": r.id, "name": name, "rssi": -60,
		"adv": map[string]interface{}{
			"kCBAdvDataLocalName":        name,
			"kCBAdvDataIsConnectable":    true,
			"kCBAdvDataManufacturerData": base64.StdEncoding.EncodeToString(mfg),
		}})
}

func (r *simRadio) write(c *simClient, msg map[string]interface{}) {
	id, charID := str(msg, "id"), str(msg, "characteristicId")
	data, err := base64.StdEncoding.DecodeString(str(msg, "value"))
	r.mu.Lock()
	connected := r.connected
	r.mu.Unlock()
	reply := map[string]interface{}{"type": "didWriteValue", "id": id, "characteristicId": charID, "error": ""}
	switch {
	case err != nil:
		reply["error"] = "bad value"
	case charID != r.charID(writeUUID):
		reply["error"] = "unknown characteristic"
	case !connected:
		reply["error"] = "not connected"
	}
	if wt, _ := msg["writeType"].(float64); wt == 0 {
		c.send(reply)
	}
	if reply["error"] != "" {
		return
	}
	r.ev.written(data)
}

func (r *simRadio) setNotify(c *simClient, msg map[string]interface{}) {
	id, charID := str(msg, "id"), str(msg, "characteristicId")
	enabled, _ := msg["enabled"].(bool)
	if n, ok := msg["enabled"].(float64); ok {
		enabled = n != 0
	}
	reply := map[string]interface{}{"type": "didUpdateNotification", "id": id, "characteristicId": charID,
		"enabled": enabled, "error": ""}
	r.mu.Lock()
	switch {
	case charID != r.charID(readUUID) && charID != r.charID(writeUUID):
		reply["error"] = "unknown characteristic"
	case !r.connected:
		reply["error"] = "not connected"
	default:
		r.notifying[charID] = enabled
	}
	r.mu.Unlock()
	if reply["error"] != "" {
		reply["enabled"] = false
	}
	c.send(reply)
}

func (r *simRadio) notify(uuid string, value []byte) bool {
	charID := r.charID(uuid)
	r.mu.Lock()
	c, connected, subscribed := r.client, r.connected, r.notifying[charID]
	if c != nil && connected && subscribed {
		if uuid == readUUID {
			r.pushedStatus++
		} else {
			r.pushedResponse++
		}
	}
	r.mu.Unlock()
	if c == nil || !connected || !subscribed {
		return false
	}
	c.send(map[string]interface{}{"type": "didUpdateValue", "id": r.id, "characteristicId": charID,
		"value": base64.StdEncoding.EncodeToString(value), "error": ""})
	return true
}

func (r *simRadio) notifyResponse(frag []byte) bool  { return r.notify(writeUUID, frag) }
func (r *simRadio) notifyStatus(payload []byte) bool { return r.notify(readUUID, payload) }

func (r *simRadio) isConnected() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.connected
}

func (r *simRadio) counts() (status, response int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.pushedStatus, r.pushedResponse
}

// hangUp is the base ending the link.
func (r *simRadio) hangUp() {
	r.mu.Lock()
	c := r.client
	r.mu.Unlock()
	r.disconnect(c, "base")
}

func (r *simRadio) disconnect(c *simClient, by string) {
	r.mu.Lock()
	was := r.connected && c != nil && r.client == c
	if was {
		r.connected = false
	}
	r.mu.Unlock()
	if c != nil {
		c.send(map[string]interface{}{"type": "didDisconnect", "id": r.id, "error": "",
			"timestamp": float64(time.Now().UnixNano())/1e9 - 978307200, "isReconnecting": false})
	}
	if was {
		log.Printf("radio: ** disconnected by the %s", by)
		r.ev.disconnected(by)
		r.discovered()
	}
}

// peripheralID makes a random identifier in the form iOS uses.
func peripheralID() string {
	b := make([]byte, 16)
	rand.Read(b)
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	x := strings.ToUpper(fmt.Sprintf("%x", b))
	return x[0:8] + "-" + x[8:12] + "-" + x[12:16] + "-" + x[16:20] + "-" + x[20:32]
}
