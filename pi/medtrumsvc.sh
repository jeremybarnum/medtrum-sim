#!/bin/bash
# medtrumsvc.sh — run the Medtrum patch emulator on the USB Bluetooth dongle, in the pod emulator's
# place. Started by medtrumsim.service, which stops podsim.service: the two share the dongle, and a
# phone has one pump. The G7 emulator keeps the built-in radio.
#   start:            sudo systemctl start medtrumsim     (stops the pod emulator)
#   back to the pod:  sudo systemctl start podsim         (stops this)
# Not enabled at boot: after a restart the Pi is a pod again.
cd /home/pi/medtrum-sim || exit 1

usb=
for d in /sys/class/bluetooth/hci*; do
  readlink -f "$d/device" | grep -q /usb && { usb=$(basename "$d"); break; }
done
if [ -z "$usb" ]; then echo "=== $(date) no USB Bluetooth adapter found — not starting ==="; exit 1; fi
# The dongle can come up soft-blocked; lift it.
for r in /sys/class/bluetooth/$usb/rfkill*; do [ -e "$r/soft" ] && sudo sh -c "echo 0 > $r/soft"; done

# No state file: a new base with a filled patch. Later starts resume the same patch.
# A new patch on demand: curl -X POST 'localhost:8083/patch?new=1'
echo "=== $(date) start on $usb ==="
MEDTRUMSIM_HCI=${usb#hci} exec ./medtrum-sim -transport ble -api :8083 -state medtrum-state.json
