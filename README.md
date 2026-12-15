# medtrum-sim — a simulated Medtrum Nano patch pump for the Sport Mode Simulator rig and the bench Pi

TEST EQUIPMENT: it delivers nothing. It stands in for a Medtrum Nano base and patch over the
Simulator's Bluetooth stand-in (ImpossiBLE), or over a Raspberry Pi's Bluetooth adapter for a real
phone or watch, so MedtrumKit talks to it as to a real patch: login, sync, status pushes, priming,
activation, basal, temp basal and bolus.

## Where it comes from

- `patch/*.c`, `patch/*.h`: the Medtrum patch core of ESP-Sim (`nightscout/ESP-Sim`,
  `components/medtrumpatch`, at 8232afd), copied unchanged. GPL-3.0 (`patch/LICENSE.esp-sim`), with
  tables from MedtrumKit (MIT, `patch/LICENSE.medtrumkit`). Behaviour ESP-Sim's authors did not
  confirm on a real patch is marked VERIFY in their sources.
- `patch/patch.go`: the Go wrapper (cgo) around that core.
- `radio.go`: the ImpossiBLE provider, after `jeremybarnum/pod` `pkg/bluetooth/impossible.go`.
- `ble.go`, `third_party/gatt`: the Bluetooth adapter transport, after libre3sim's.
- `main.go`: the base, its saved state and the control API.

## Use with the rig

The rig runs it in place of the pod simulator: in `sportmode-sim/.sims-medtrum`,
`POD_SIM=<this folder>/medtrum-sim` (slot 6). Then, from `sportmode-sim`:

    go build -o medtrum-sim .            # here
    RIG=medtrum TIME_SCALE=5 ./sim.sh start -fresh

`-fresh` puts a new filled patch on the base (serial and Bluetooth identity kept). In the phone's
Medtrum setup the serial is `4A12D828` (MD0201, 200 U; `-serial 52DF1614` is an MD8301, 300 U).

Control API (default `:8089`; the rig passes its slot's port, 8149 for slot 6):
- `GET /status`: the patch, the link, pushes sent, commands by name.
- `POST /patch?new=1` a new patch; `state=`, `reservoir=` (U), `fault=`, `alarm=`; `hangup=1` drops the
  link; `statusEvery=` (a Go duration) how often status is pushed while connected (default 1 s: what
  ESP-Sim does; a real patch's rhythm is not known).

The state is saved every minute, 5 s after a change, and when the simulator is stopped.

## Run it on a Raspberry Pi, for a real phone or watch

`-transport ble` serves the same base on a Linux Bluetooth adapter (`ble.go`): libre3sim's adapter
transport (a vendored `paypal/gatt` talking HCI directly, `third_party/gatt`) with the Medtrum base's
GATT table. The advertisement is ESP-Sim's: the name "MT" and Medtrum's manufacturer data (company
0x4781, the serial reversed, device type and version), every 152.5 ms. The base takes a random static
address made from its serial (`C6:4D:` then the serial), not the adapter's own, so a phone that knew
the adapter as another emulator sees a different device.

The patch core is C, so build on the Pi (it has Go and gcc):

    rsync -a --delete --exclude medtrum-sim --exclude .git --exclude '*.json' ./ pi@podsim.local:medtrum-sim/src/
    ssh pi@podsim.local 'cd ~/medtrum-sim/src && /usr/local/go/bin/go build -o ../medtrum-sim . \
      && sudo setcap cap_net_raw,cap_net_admin+eip ../medtrum-sim'   # setcap again after every build

On the bench Pi (`podsim`, installed 2026-12-14) it runs as `medtrumsim.service`
(`~/medtrum-sim/medtrumsvc.sh`), on the USB Bluetooth dongle in the pod emulator's place. The two
services conflict, so starting one stops the other; the Medtrum one is not enabled at boot, so after a
restart the Pi is a pod again. The G7 emulator keeps the built-in radio.

    ssh pi@podsim.local 'sudo systemctl start medtrumsim'   # Medtrum (stops the pod emulator)
    ssh pi@podsim.local 'sudo systemctl start podsim'       # back to the pod
    ssh pi@podsim.local 'journalctl -u medtrumsim -f'       # its log
    curl podsim.local:8083/status                           # the patch, the link, commands by name
    curl -X POST 'podsim.local:8083/patch?new=1'            # a new filled patch

In the app's Medtrum setup the base serial is `4A12D828`. There is no password, code or Bluetooth
pairing: the session key is worked out from the serial. `MEDTRUMSIM_HCI=<n>` pins the adapter by index.

Not known, as for the Simulator transport: what a real base does with a second central (this one
admits one link), and how often a real patch pushes its status. The adapter library does not say why a
link ended, so the log reads "disconnected by the app or range". The Pi's `body` service models
glucose from the pod emulator's insulin, not from this patch.

## Differences from ESP-Sim's board

- The patch clock is passed whole seconds: the core counts whole seconds since its last tick and moves
  its mark on every call, so a call under a second after the last one lost that part of a second
  (priming took about twice as long as it should).
- Any controller that knows the serial is let in, as on ESP-Sim; the session token is stored, not
  checked. Whether a real patch checks it is not known.

## Tests

    go test ./patch/

Login with the right key and a wrong one, sync, subscribe, a status push.

## License

GPL-3.0 (`LICENSE`), because the patch core is ESP-Sim's (GPL-3.0). The tables taken from
MedtrumKit keep their MIT notice (`patch/LICENSE.medtrumkit`).
