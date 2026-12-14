package patch

import "testing"

func send(t *testing.T, pt *Patch, cmd, seq byte, content []byte) []byte {
	t.Helper()
	var resp [][]byte
	for _, f := range EncodeRequest(cmd, seq, content) {
		_, frags, complete, handled := pt.Feed(f)
		if complete && !handled {
			t.Fatalf("command %d not handled", cmd)
		}
		resp = append(resp, frags...)
	}
	if len(resp) == 0 {
		t.Fatalf("command %d: no response", cmd)
	}
	return resp[0]
}

func TestSessionAndDelivery(t *testing.T) {
	sn := [4]byte{0x4A, 0x12, 0xD8, 0x28}
	if m := Model(sn); m != "MD0201" {
		t.Fatalf("model %s", m)
	}
	pt := New(sn)
	pt.SetState(2)
	pt.SetReservoir(200 * 20)
	pt.SetPatchID([4]byte{0x34, 0x12})
	pt.Tick(1_000_000)
	auth := append([]byte{2, 1, 2, 3, 4}, GenKey(sn)...)
	r := send(t, pt, 5, 1, auth)
	if r[4] != 0 || r[5] != 0 || !pt.Authenticated() {
		t.Fatalf("auth refused: % x", r)
	}
	bad := send(t, New(sn), 5, 1, []byte{2, 1, 2, 3, 4, 9, 9, 9, 9})
	if bad[4] == 0 && bad[5] == 0 {
		t.Fatalf("bad key accepted")
	}
	send(t, pt, 3, 2, nil)                // SYNCHRONIZE
	send(t, pt, 4, 3, []byte{0xff, 0xff}) // SUBSCRIBE
	if len(pt.Notification()) == 0 {
		t.Fatal("no status")
	}
	t.Logf("status after session: %+v", pt.Status())
}
