package agent

import (
	"encoding/binary"
	"testing"
)

func nlMessage(kind, flags uint16, seq uint32, body []byte) []byte {
	msg := make([]byte, nlmsgHdrLen, nlmsgHdrLen+len(body))
	order := binary.NativeEndian

	order.PutUint32(msg[0:], uint32(nlmsgHdrLen+len(body)))
	order.PutUint16(msg[4:], kind)
	order.PutUint16(msg[6:], flags)
	order.PutUint32(msg[8:], seq)

	return append(msg, body...)
}

func nlAttr(kind uint16, value []byte) []byte {
	attr := make([]byte, 4, 4+len(value)+3)
	binary.NativeEndian.PutUint16(attr[0:], uint16(4+len(value)))
	binary.NativeEndian.PutUint16(attr[2:], kind)
	attr = append(attr, value...)

	for len(attr)%4 != 0 {
		attr = append(attr, 0)
	}

	return attr
}

func s32(v int32) []byte {
	return binary.NativeEndian.AppendUint32(nil, uint32(v))
}

func nlError(seq uint32, errno int32) []byte {
	return nlMessage(nlmsgError, 0, seq, append(s32(-errno), make([]byte, nlmsgHdrLen)...))
}

func TestNSIDRequestLayout(t *testing.T) {
	msg := nsidRequest(rtmNewNSID, nlmFAck, 7, nsidAttr{netnsaFD, 5}, nsidAttr{netnsaNSID, -1})
	order := binary.NativeEndian

	if len(msg) != 36 || order.Uint32(msg) != 36 || order.Uint16(msg[4:]) != rtmNewNSID ||
		order.Uint16(msg[6:]) != nlmFRequest|nlmFAck || order.Uint32(msg[8:]) != 7 || msg[16] != 0 {
		t.Fatalf("header % x", msg[:20])
	}

	for i, want := range []struct {
		kind  uint16
		value int32
	}{{netnsaFD, 5}, {netnsaNSID, -1}} {
		at := msg[20+8*i:]
		if order.Uint16(at) != 8 || order.Uint16(at[2:]) != want.kind || int32(order.Uint32(at[4:])) != want.value {
			t.Fatalf("attribute %d: % x", i, at[:8])
		}
	}
}

func TestParseNSIDReply(t *testing.T) {
	rtgen := make([]byte, rtgenLen)
	reply := func(attrs ...[]byte) []byte {
		body := append([]byte(nil), rtgen...)
		for _, a := range attrs {
			body = append(body, a...)
		}

		return nlMessage(rtmNewNSID, 0, 9, body)
	}

	for name, c := range map[string]struct {
		data        []byte
		nsid, errno int32
		wantErr     bool
	}{
		"nsid":               {data: reply(nlAttr(netnsaNSID, s32(3))), nsid: 3},
		"unassigned":         {data: reply(nlAttr(netnsaNSID, s32(-1))), nsid: -1},
		"other attr first":   {data: reply(nlAttr(5, []byte{1}), nlAttr(netnsaNSID, s32(4))), nsid: 4},
		"enoent":             {data: nlError(9, 2), errno: 2},
		"ack":                {data: nlError(9, 0)},
		"no nsid":            {data: reply(nlAttr(5, s32(1))), wantErr: true},
		"short nsid":         {data: reply(nlAttr(netnsaNSID, []byte{1, 2})), wantErr: true},
		"another request":    {data: nlMessage(rtmNewNSID, 0, 8, append(rtgen, nlAttr(netnsaNSID, s32(1))...)), wantErr: true},
		"multipart":          {data: nlMessage(rtmNewNSID, nlmFMulti, 9, append(rtgen, nlAttr(netnsaNSID, s32(1))...)), wantErr: true},
		"truncated":          {data: reply(nlAttr(netnsaNSID, s32(1)))[:20], wantErr: true},
		"trailing":           {data: append(reply(nlAttr(netnsaNSID, s32(1))), 0, 0, 0, 0), wantErr: true},
		"error truncated":    {data: nlMessage(nlmsgError, 0, 9, s32(-2)), wantErr: true},
		"unexpected type":    {data: nlMessage(rtmGetNSID, 0, 9, rtgen), wantErr: true},
		"attribute overflow": {data: reply([]byte{40, 0, 1, 0, 0, 0, 0, 0}), wantErr: true},
		"header only":        {data: nlMessage(rtmNewNSID, 0, 9, nil), wantErr: true},
		"duplicate nsid":     {data: reply(nlAttr(netnsaNSID, s32(3)), nlAttr(netnsaNSID, s32(3))), wantErr: true},
		"malformed after":    {data: reply(nlAttr(netnsaNSID, s32(3)), []byte{2, 0, 5, 0}), wantErr: true},
		"truncated after":    {data: reply(nlAttr(netnsaNSID, s32(3)), []byte{1, 2}), wantErr: true},
	} {
		t.Run(name, func(t *testing.T) {
			nsid, errno, err := parseNSIDReply(c.data, 9)
			if (err != nil) != c.wantErr || !c.wantErr && (nsid != c.nsid || errno != c.errno) {
				t.Fatalf("got %d %d %v", nsid, errno, err)
			}
		})
	}
}
