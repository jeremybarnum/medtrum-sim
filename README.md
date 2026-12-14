# medtrum-sim — a simulated Medtrum Nano patch pump for the Sport Mode Simulator rig

TEST EQUIPMENT: it delivers nothing. It stands in for a Medtrum Nano base and patch over the
Simulator's Bluetooth stand-in (ImpossiBLE), so the phone's and the watch's MedtrumKit talk to it as
to a real patch: login, sync, status pushes, priming, activation, basal, temp basal and bolus.

## Where it comes from

- `patch/*.c`, `patch/*.h`: the Medtrum patch core of ESP-Sim (`nightscout/ESP-Sim`,
  `components/medtrumpatch`, at 8232afd), copied unchanged. GPL-3.0 (`patch/LICENSE.esp-sim`), with
  tables from MedtrumKit (MIT, `patch/LICENSE.medtrumkit`). Behaviour ESP-Sim's authors did not
  confirm on a real patch is marked VERIFY in their sources.
- `patch/patch.go`: the Go wrapper (cgo) around that core.
- `radio.go`: the ImpossiBLE provider, after `jeremybarnum/pod` `pkg/bluetooth/impossible.go`.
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

## Differences from ESP-Sim's board

- The patch clock is passed whole seconds: the core counts whole seconds since its last tick and moves
  its mark on every call, so a call under a second after the last one lost that part of a second
  (priming took about twice as long as it should).
- Any controller that knows the serial is let in, as on ESP-Sim; the session token is stored, not
  checked. Whether a real patch checks it is not known.

## Tests

    go test ./patch/

Login with the right key and a wrong one, sync, subscribe, a status push.
