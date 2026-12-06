package agent

import (
	"encoding/binary"
	"errors"
	"fmt"
)

// Requests and replies for the VM namespace's table of namespace ids (RTM_*NSID), encoded by hand:
// stdlib syscall has no helpers for them and the module takes no dependencies. Netlink uses host order.
const (
	rtmNewNSID  = 88
	rtmGetNSID  = 90
	netnsaNSID  = 1
	netnsaFD    = 3
	nlmsgError  = 2
	nlmFRequest = 1
	nlmFAck     = 4
	nlmFMulti   = 2
	nlmsgHdrLen = 16
	rtgenLen    = 4 // struct rtgenmsg, padded
	nsidAttrLen = 8
)

type nsidAttr struct {
	kind  uint16
	value int32
}

func nsidRequest(msgType, flags uint16, seq uint32, attrs ...nsidAttr) []byte {
	size := nlmsgHdrLen + rtgenLen + nsidAttrLen*len(attrs)
	msg := make([]byte, size)
	order := binary.NativeEndian

	order.PutUint32(msg[0:], uint32(size))
	order.PutUint16(msg[4:], msgType)
	order.PutUint16(msg[6:], flags|nlmFRequest)
	order.PutUint32(msg[8:], seq)

	for i, a := range attrs {
		at := msg[nlmsgHdrLen+rtgenLen+nsidAttrLen*i:]
		order.PutUint16(at[0:], nsidAttrLen)
		order.PutUint16(at[2:], a.kind)
		order.PutUint32(at[4:], uint32(a.value))
	}

	return msg
}

// parseNSIDReply reads the kernel's single message answering seq: an RTM_NEWNSID's nsid, or an
// NLMSG_ERROR's errno, 0 for an acknowledgement. Anything else, truncated or for another request,
// is an error.
func parseNSIDReply(data []byte, seq uint32) (nsid, errno int32, err error) {
	order := binary.NativeEndian

	if len(data) < nlmsgHdrLen {
		return 0, 0, errors.New("nsid reply truncated")
	}

	size, kind, flags := order.Uint32(data[0:]), order.Uint16(data[4:]), order.Uint16(data[6:])
	if size < nlmsgHdrLen || int(size) != len(data) || flags&nlmFMulti != 0 || order.Uint32(data[8:]) != seq {
		return 0, 0, errors.New("nsid reply malformed or for another request")
	}

	body := data[nlmsgHdrLen:]

	switch kind {
	case nlmsgError:
		// The error is followed by the request's own header.
		if len(body) < 4+nlmsgHdrLen {
			return 0, 0, errors.New("nsid error reply truncated")
		}

		return 0, -int32(order.Uint32(body)), nil

	case rtmNewNSID:
		return parseNSIDAttr(body)

	default:
		return 0, 0, fmt.Errorf("unexpected nsid reply type %d", kind)
	}
}

// parseNSIDAttr reads the one NETNSA_NSID attribute after the rtgenmsg header. Other attributes are
// skipped, but every one must be well formed.
func parseNSIDAttr(body []byte) (int32, int32, error) {
	order := binary.NativeEndian

	if len(body) < rtgenLen {
		return 0, 0, errors.New("nsid reply truncated")
	}

	var found []int32

	for attrs := body[rtgenLen:]; len(attrs) > 0; {
		size := 0
		if len(attrs) >= 4 {
			size = int(order.Uint16(attrs[0:]))
		}

		if size < 4 || size > len(attrs) {
			return 0, 0, errors.New("nsid attribute malformed")
		}

		if order.Uint16(attrs[2:]) == netnsaNSID {
			if size != nsidAttrLen {
				return 0, 0, errors.New("nsid attribute malformed")
			}

			found = append(found, int32(order.Uint32(attrs[4:])))
		}

		attrs = attrs[min((size+3)&^3, len(attrs)):]
	}

	if len(found) != 1 {
		return 0, 0, fmt.Errorf("nsid reply with %d nsids", len(found))
	}

	return found[0], 0, nil
}
