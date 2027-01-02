package main

import (
	"encoding/binary"
	"fmt"
	"io"
)

/*
 * Overview of the wayland protocol:
 * Communication happens over the unix socket. The client sends messages called requests to the server and the server sends messages called events to the client.
 * Messages are composed of host byte-order 32-bit words and are prefixed by a 2-word header.
 * First word of the header is an id of the object that you send request to/receive event from. Higher half of the second word is the message size in bytes (including header).
 * Lower half is the request/event opcode. Opcodes for requests and events are assigned separately per interface starting from 0 in order of appearence in the xml that defines the interface.
 * Requests are processed in order. Errors are signaled using wl_display.error event using codes from the "error" enum in xml.
 * All objects in this file are allocated by client by passing new_id arguments in requests.
 * Initially two objects exist: null object at id 0 and wl_display at id 1.
 *
 * Types:
 * uint: 32-bit unsigned integer. Encoded as-is in a word.
 * string: utf-8 encoded string. Encoded as a word containing length in bytes (with null terminator) followed by string contents with null terminator and is padded to word boundary.
 * object: 32-bit object id. Encoded as uint.
 * new_id: newly created object id. Allocated by the client from the range of [2, 0xfeffffff]. Must not exceed highest allocated id+1.
 * 		   Encoded as uint. If interface of a new object is not specified in xml it is preceeded by a string specifying the interface name and a uint specifying the version.
 * fd: file descriptor. Not encoded in the message and is passed as ancillary data.
 *     Position of ancillary data in the stream is undefined, but must match the order of messages and order of arguments in the message.
 * 	   libwayland-client attaches them to the first byte of a batch.
 */

// From wayland.xml: https://gitlab.freedesktop.org/wayland/wayland/-/blob/f2ecaa61a3a82944ae069de5413104ab7ba2109f/protocol/wayland.xml
const (
	WlDisplayReqSync        = iota // (callback new_id<wl_callback>)
	WlDisplayReqGetRegistry        // (registry new_id<wl_registry>)
)

const (
	WlDisplayEvError    = iota // (object_id object, code uint, message string)
	WlDisplayEvDeleteId        // (id uint)
)

const (
	WlDisplayErrInvalidObject  = 0
	WlDisplayErrInvalidMethod  = 1
	WlDisplayErrNoMemory       = 2
	WlDisplayErrImplementation = 3
)

const (
	// official signature is (name uint, id new_id)
	WlRegistryReqBind = iota // (name uint, interface string, version uint, id new_id<interface>)
)

const (
	WlRegistryEvGlobal       = iota // (name uint, interface string, version uint)
	WlRegistryEvGlobalRemove        // (name uint)
)

const (
	WlCallbackEvDone = iota // (callback_data uint)
)

// pads x to word boundary
func wlPad(x int) int {
	return (x + 3) / 4 * 4
}

func WlReadMessage(r io.Reader) ([]byte, uint32, uint16, error) {
	var header [2]uint32
	err := binary.Read(r, binary.NativeEndian, &header)
	if err != nil {
		return nil, 0, 0, fmt.Errorf("reading message header: %w", err)
	}
	object := header[0]
	size, opcode := header[1]>>16, uint16(header[1]&(1<<16-1))
	switch {
	case size < 8:
		return nil, 0, 0, fmt.Errorf("message too small (size=%v)", size)
	case size%4 != 0:
		return nil, 0, 0, fmt.Errorf("message not aligned (size=%v)", size)
	}
	var msg = make([]byte, size-8)
	_, err = io.ReadFull(r, msg)
	if err != nil {
		return nil, 0, 0, fmt.Errorf("reading message contents: %w", err)
	}
	return msg, object, opcode, nil
}

func WlReadUint32(msg []byte) ([]byte, uint32, error) {
	if len(msg) < 4 {
		return msg, 0, io.ErrUnexpectedEOF
	}
	return msg[4:], binary.NativeEndian.Uint32(msg), nil
}

func WlReadString(msg []byte) ([]byte, string, error) {
	if len(msg) < 4 {
		return msg, "", io.ErrUnexpectedEOF
	}
	slen := binary.NativeEndian.Uint32(msg)
	if slen == 0 {
		return msg[4:], "", nil // technically it is null string
	}
	if 4+wlPad(int(slen)) > len(msg) {
		return msg, "", fmt.Errorf("string too long (length=%v, remaining=%v)", 4+wlPad(int(slen)), len(msg))
	}
	if msg[4+slen-1] != 0 {
		return msg, "", fmt.Errorf("missing null terminator")
	}
	return msg[4+wlPad(int(slen)):], string(msg[4 : 4+slen-1]), nil
}

type wlHeader struct {
	object uint32
	opcode uint16
	size   int
}

type WlMessageRecorder struct {
	contents   []any
	lastHeader *wlHeader
	size       int
}

func (rec *WlMessageRecorder) Header(object uint32, opcode uint16) {
	h := wlHeader{object: object, opcode: opcode, size: 0}
	rec.lastHeader = &h
	rec.contents = append(rec.contents, &h)
	rec.size += 8
}

func (rec *WlMessageRecorder) Uint32(x uint32) {
	rec.contents = append(rec.contents, x)
	rec.lastHeader.size += 4
	rec.size += 4
}

func (rec *WlMessageRecorder) String(s string) {
	rec.contents = append(rec.contents, s)
	wlStrLen := 4 + wlPad(len(s)+1)
	rec.lastHeader.size += wlStrLen
	rec.size += wlStrLen
}

func (rec *WlMessageRecorder) Finish() []byte {
	var buffer = make([]byte, rec.size)
	var pos = 0
	for _, obj := range rec.contents {
		switch obj := obj.(type) {
		case *wlHeader:
			binary.NativeEndian.PutUint32(buffer[pos:], obj.object)
			binary.NativeEndian.PutUint32(buffer[pos+4:], uint32(8+obj.size)<<16|uint32(obj.opcode))
			pos += 8
		case uint32:
			binary.NativeEndian.PutUint32(buffer[pos:], obj)
			pos += 4
		case string:
			binary.NativeEndian.PutUint32(buffer[pos:], uint32(len(obj)+1))
			copy(buffer[pos+4:], obj)
			// null terminator is added as part of the padding
			pos += 4 + wlPad(len(obj)+1)
		default:
			panic("unexpected type")
		}
	}
	rec.contents = rec.contents[:0]
	rec.lastHeader = nil
	rec.size = 0
	return buffer
}

type WaylandProtocolError struct {
	Object  uint32
	Code    uint32
	Message string
}

func (err WaylandProtocolError) Error() string {
	return fmt.Sprintf("wayland error: object=%v, code=%v, message=%v", err.Object, err.Code, err.Message)
}

func WlWrapError(msg []byte) error {
	msg, object, err := WlReadUint32(msg)
	if err != nil {
		return fmt.Errorf("reading wl_display.error object field: %w", err)
	}
	msg, code, err := WlReadUint32(msg)
	if err != nil {
		return fmt.Errorf("reading wl_display.error code field: %w", err)
	}
	msg, message, err := WlReadString(msg)
	if err != nil {
		return fmt.Errorf("reading wl_display.error message field: %w", err)
	}
	return WaylandProtocolError{Object: object, Code: code, Message: message}
}

const (
	WlNullId    = 0
	WlDisplayId = 1
)
