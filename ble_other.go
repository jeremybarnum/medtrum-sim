//go:build !linux
// +build !linux

package main

import "errors"

func newBLERadio(ev radioEvents, serial [4]byte) (radio, error) {
	return nil, errors.New("the Bluetooth transport needs Linux; use -transport impossible for the iOS Simulator")
}
