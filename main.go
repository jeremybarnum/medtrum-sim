// medtrum-sim: a simulated Medtrum Nano pump base and patch for Loop: in the
// iOS Simulator, behind sportmode-sim's impossible-mux, or on a Linux
// Bluetooth adapter (a Raspberry Pi) for a real phone or watch. The patch
// model is ESP-Sim's portable core (package patch); this file runs it on the
// machine's clock, keeps it in a state file and serves a small control API.
//
// TEST EQUIPMENT ONLY: it delivers no insulin and nothing it reports reflects
// a real device. Never use it, or an app paired to it, for therapy.
//
// It takes the pod simulator's flags, so sportmode-sim runs it in a rig's pod
// slot with POD_SIM=<this binary> in the rig's .sims file:
//
//	medtrum-sim -transport impossible -socket <path> -api :8099 -state <file> [-fresh]
//
// On a Raspberry Pi: medtrum-sim -transport ble -api :8083 (see the README).
package main

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"math"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"medtrumsim/patch"
)

var commandNames = map[byte]string{3: "SYNCHRONIZE", 4: "SUBSCRIBE", 5: "AUTH_REQ", 6: "GET_DEVICE_TYPE",
	10: "SET_TIME", 11: "GET_TIME", 12: "SET_TIME_ZONE", 16: "PRIME", 18: "ACTIVATE", 19: "SET_BOLUS",
	20: "CANCEL_BOLUS", 21: "SET_BASAL_PROFILE", 24: "SET_TEMP_BASAL", 25: "CANCEL_TEMP_BASAL",
	28: "SUSPEND_PUMP", 29: "RESUME_PUMP", 30: "POLL_PATCH", 31: "STOP_PATCH", 34: "READ_BOLUS_STATE",
	35: "SET_PATCH", 36: "SET_BOLUS_MOTOR", 99: "GET_RECORD", 115: "CLEAR_ALARM"}

type base struct {
	mu          sync.Mutex
	pt          *patch.Patch
	radio       radio
	statePath   string
	peripheral  string
	units       int
	statusEvery time.Duration
	lastStatus  time.Time
	dirty       bool
	savedAt     time.Time
	away        bool // out of range: no advertising, connects refused by the mux instead
	commands    map[string]int
	started     time.Time
}

type savedState struct {
	Peripheral string `json:"peripheral"`
	Units      int    `json:"units"`
	Patch      string `json:"patch"` // base64 of the C struct; same build only
	SavedAt    string `json:"savedAt"`
}

func nowMs() int64 { return time.Now().UnixMilli() }

// newPatch puts a fresh, filled patch on the base, keeping the serial: what a
// person does after a patch ends.
func (b *base) newPatch() {
	sn := b.pt.Serial()
	b.pt = patch.New(sn)
	b.pt.SetState(2) // FILLED
	b.pt.SetReservoir(b.units * 20)
	b.pt.SetBattery(5901296)
	var id [4]byte
	rand.Read(id[:2])
	b.pt.SetPatchID(id)
	b.dirty = true
	log.Printf("base: a new patch, id %d, %d U", b.pt.PatchID(), b.units)
}

func (b *base) save() {
	st := savedState{Peripheral: b.peripheral, Units: b.units,
		Patch: base64.StdEncoding.EncodeToString(b.pt.Snapshot()), SavedAt: time.Now().Format(time.RFC3339)}
	data, _ := json.MarshalIndent(st, "", "  ")
	tmp := b.statePath + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		log.Printf("base: saving: %v", err)
		return
	}
	os.Rename(tmp, b.statePath)
	b.dirty = false
	b.savedAt = time.Now()
}

func (b *base) load() bool {
	data, err := os.ReadFile(b.statePath)
	if err != nil {
		return false
	}
	var st savedState
	if json.Unmarshal(data, &st) != nil {
		return false
	}
	raw, err := base64.StdEncoding.DecodeString(st.Patch)
	if err != nil {
		return false
	}
	pt := patch.New([4]byte{})
	if err := pt.Restore(raw); err != nil {
		log.Printf("base: %v; a fresh base", err)
		return false
	}
	b.pt, b.peripheral = pt, st.Peripheral
	if st.Units > 0 {
		b.units = st.Units
	}
	return true
}

// ---- radio events ----

func (b *base) connected(app string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.pt.ResetSession()
	log.Printf("base: %s connected", app)
}

func (b *base) disconnected(by string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.pt.ResetSession()
	b.dirty = true
	log.Printf("base: link ended (%s)", by)
}

func (b *base) advert() (string, []byte) {
	b.mu.Lock()
	defer b.mu.Unlock()
	sn := b.pt.AdvertBytes()
	// Medtrum's company id 0x4781, the serial reversed, then device type and version.
	return "MT", []byte{0x81, 0x47, sn[0], sn[1], sn[2], sn[3], 0x01, 0x01}
}

func (b *base) written(data []byte) {
	b.mu.Lock()
	b.pt.Tick(nowMs())
	cmd, frags, complete, handled := b.pt.Feed(data)
	var status []byte
	if complete {
		name := commandNames[cmd]
		if name == "" {
			name = fmt.Sprintf("command %d", cmd)
		}
		b.commands[name]++
		if handled {
			st := b.pt.Status()
			log.Printf("patch: %s -> %d fragment(s); state %s, reservoir %.2f U", name, len(frags), st.StateName, st.ReservoirU)
			status = b.pt.Notification()
			b.lastStatus = time.Now()
			b.dirty = true
		} else {
			log.Printf("patch: %s not implemented; no answer", name)
		}
	}
	b.mu.Unlock()
	for _, f := range frags {
		b.radio.notifyResponse(f)
	}
	if status != nil {
		b.radio.notifyStatus(status)
	}
}

// run ticks the patch each second and pushes its status every statusEvery
// while the app listens; ESP-Sim's board pushes it each idle second. What a
// real patch does here is not known.
func (b *base) run() {
	t := time.NewTicker(time.Second)
	for range t.C {
		b.mu.Lock()
		b.pt.Tick(nowMs())
		var status []byte
		if b.statusEvery > 0 && time.Since(b.lastStatus) >= b.statusEvery && b.radio.isConnected() {
			status = b.pt.Notification()
			b.lastStatus = time.Now()
		}
		if b.dirty && time.Since(b.savedAt) > 5*time.Second || time.Since(b.savedAt) > time.Minute {
			b.save()
		}
		b.mu.Unlock()
		if status != nil {
			b.radio.notifyStatus(status)
		}
	}
}

// ---- control API ----

func (b *base) api(addr string) {
	mux := http.NewServeMux()
	mux.HandleFunc("/status", func(w http.ResponseWriter, r *http.Request) {
		b.mu.Lock()
		st := b.pt.Status()
		cmds := map[string]int{}
		for k, v := range b.commands {
			cmds[k] = v
		}
		b.mu.Unlock()
		pushedStatus, pushedResponse := b.radio.counts()
		w.Header().Set("Content-Type", "application/json")
		// "delivered": what the reservoir has given since the fill, as the pod simulator reports it.
		json.NewEncoder(w).Encode(map[string]interface{}{"patch": st, "connected": b.radio.isConnected(),
			"delivered":  math.Round((float64(b.units)-st.ReservoirU)*100) / 100,
			"peripheral": b.peripheral, "pushedStatus": pushedStatus, "pushedResponse": pushedResponse,
			"commands": cmds, "statusEvery": b.statusEvery.String(), "since": b.started.Format(time.RFC3339)})
	})
	// POST /patch?new=1 | state=<n> | reservoir=<U> | fault=<state> | alarm=<flags> | hangup=1 | statusEvery=<duration>
	mux.HandleFunc("/patch", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "POST", http.StatusMethodNotAllowed)
			return
		}
		q := r.URL.Query()
		hang := false
		b.mu.Lock()
		if q.Get("new") != "" {
			b.newPatch()
		}
		if v := q.Get("state"); v != "" {
			n, _ := strconv.Atoi(v)
			b.pt.SetState(byte(n))
		}
		if v := q.Get("reservoir"); v != "" {
			u, _ := strconv.ParseFloat(v, 64)
			b.pt.SetReservoir(int(u * 20))
		}
		if v := q.Get("fault"); v != "" {
			n, _ := strconv.Atoi(v)
			b.pt.SetFault(byte(n))
		}
		if v := q.Get("alarm"); v != "" {
			n, _ := strconv.ParseUint(v, 0, 16)
			b.pt.SetAlarmFlags(uint16(n))
		}
		if v := q.Get("statusEvery"); v != "" {
			if d, err := time.ParseDuration(v); err == nil {
				b.statusEvery = d
			}
		}
		hang = q.Get("hangup") != ""
		b.dirty = true
		st := b.pt.Status()
		b.mu.Unlock()
		if hang {
			b.radio.hangUp()
		}
		json.NewEncoder(w).Encode(st)
	})
	log.Printf("api: listening on %s", addr)
	log.Fatal(http.ListenAndServe(addr, mux))
}

func main() {
	transport := flag.String("transport", "impossible", "impossible (the iOS Simulator through ImpossiBLE) or ble (a Linux Bluetooth adapter)")
	socket := flag.String("socket", "/tmp/impossible-pod.sock", "the provider socket the mux connects to")
	api := flag.String("api", ":8089", "control API address")
	state := flag.String("state", "medtrum-state.json", "state file (any name; the rig passes pod-state.toml)")
	fresh := flag.Bool("fresh", false, "a new patch on the base (the serial and peripheral are kept)")
	serial := flag.String("serial", "4A12D828", "the base serial as the app's user types it (4A12D828 = MD0201 200U; 52DF1614 = MD8301 300U)")
	statusEvery := flag.Duration("status-every", time.Second, "push the patch status this often while connected (0: only after a command)")
	flag.Parse()
	log.SetFlags(log.Ldate | log.Ltime | log.Lmicroseconds)
	if *transport != "impossible" && *transport != "ble" {
		log.Fatalf("transport %q: want impossible or ble", *transport)
	}
	snBytes, err := hex.DecodeString(strings.TrimSpace(*serial))
	if err != nil || len(snBytes) != 4 {
		log.Fatalf("serial %q: 8 hex digits", *serial)
	}
	var sn [4]byte
	copy(sn[:], snBytes)

	b := &base{statePath: *state, statusEvery: *statusEvery, commands: map[string]int{}, started: time.Now()}
	b.units = 200
	if patch.Model(sn) == "MD8301" {
		b.units = 300
	}
	loaded := b.load()
	if !loaded {
		b.pt = patch.New(sn)
		b.peripheral = peripheralID()
		b.newPatch()
	} else if *fresh {
		b.newPatch()
	}
	if b.peripheral == "" {
		b.peripheral = peripheralID()
	}
	b.save()
	st := b.pt.Status()
	log.Printf("simulating a Medtrum %s, serial %s; patch %d, state %s, %.2f U. TEST EQUIPMENT: delivers nothing.",
		st.Model, st.Serial, st.PatchID, st.StateName, st.ReservoirU)

	if *transport == "ble" {
		b.radio, err = newBLERadio(b, b.pt.Serial())
	} else {
		b.radio, err = newSimRadio(b, *socket, b.peripheral)
	}
	if err != nil {
		log.Fatal(err)
	}
	if s, ok := b.radio.(interface{ start() error }); ok {
		if err := s.start(); err != nil {
			log.Fatal(err)
		}
	}
	// The state is saved on a timer; a stop saves it too, so a restart resumes where the patch was.
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGTERM, syscall.SIGINT)
	go func() {
		<-stop
		b.mu.Lock()
		b.save()
		b.mu.Unlock()
		log.Printf("stopped; state saved")
		os.Exit(0)
	}()
	go b.run()
	b.api(*api)
}
