package usbcodec

// Morningstar implements the protocol of Morningstar's web editor for the ML10X
// over USB-MIDI SysEx. The framing comes from a capture of the editor, the
// operations' meaning from the editor itself (https://editor.morningstar.io):
//
//	F0 00 21 24 <model> 00 <op1> <op2> <8-byte payload> <cksum> F7
//	         └ Morningstar mfg ┘  │  └ op2: operation
//	                              └ op1 (message class): 00 request / 01 status / 06 data
//	cksum = XOR(all preceding bytes) & 0x7F
//
// A request can change what the device plays: 0x12 selects a preset, 0x14
// scrolls, 0x16 selects a bank and 0x17 loads the preset again. 0x16 looks like
// a read, as the device answers it with the bank's first preset, which is then
// the active one. BuildRead builds only the operations that ask (msReads).
// Writes are not implemented, so BuildWrite returns nil.
type Morningstar struct {
	mfg   []byte // manufacturer id (00 21 24)
	model byte   // model id (ML10X: 0x07)
}

// Message classes (op1) seen on the wire.
const (
	msClassRequest = 0x00 // host -> device
	msClassStatus  = 0x01 // device -> host: ack / small value
	msClassData    = 0x06 // device -> host: TLV data block
)

// msReads are the operations (op2) that ask and change nothing: connect and
// disconnect, controller settings, preset settings, the two the editor sends
// after connecting (they bring settings, current preset and names), and the
// firmware version.
var msReads = map[byte]bool{
	0x00: true, 0x01: true, 0x10: true, 0x11: true, 0x13: true, 0x15: true, 0x18: true,
}

// defaultMorningstarMfg / defaultMorningstarModel are applied when Config leaves
// them unset (the ML10X model id 0x07 was discovered live).
var defaultMorningstarMfg = []byte{0x00, 0x21, 0x24}

const defaultMorningstarModel = 0x07

// NewMorningstar builds a Morningstar codec, defaulting the manufacturer to
// 00 21 24 and the model to 0x07 (ML10X) when unset.
func NewMorningstar(cfg Config) *Morningstar {
	c := &Morningstar{
		mfg:   append([]byte(nil), cfg.Mfg...),
		model: defaultMorningstarModel,
	}
	if len(c.mfg) == 0 {
		c.mfg = append([]byte(nil), defaultMorningstarMfg...)
	}
	if len(cfg.Model) > 0 {
		c.model = cfg.Model[0]
	}
	return c
}

// Protocol returns the Morningstar protocol id.
func (c *Morningstar) Protocol() string { return ProtocolMorningstar }

// BuildIdentify returns nil: the Morningstar editor has no identity request, the
// device is identified by its replies to the reads.
func (c *Morningstar) BuildIdentify() []byte { return nil }

// DecodeIdentity reports a recognised Morningstar frame as an Identity (mfg from
// the SysEx header, model in DeviceID). ok is false for any other frame.
func (c *Morningstar) DecodeIdentity(reply []byte) (Identity, bool) {
	if !c.isFrame(reply) {
		return Identity{}, false
	}
	return Identity{
		Manufacturer: c.mfg[len(c.mfg)-1],
		DeviceID:     c.model,
		Raw:          append([]byte(nil), reply...),
	}, true
}

// BuildRead frames a read request. addr is the operation (op2); the request is
// nil for one that isn't among msReads. size is unused: the device streams whole
// TLV blocks. The matcher accepts any Morningstar frame; the session correlates
// streamed blocks by arrival.
func (c *Morningstar) BuildRead(addr int64, size int) ([]byte, func([]byte) bool) {
	if addr < 0 || addr > 0x7F || !msReads[byte(addr)] {
		return nil, nil
	}
	return c.buildRequest(byte(addr)), c.isFrame
}

// DecodeRead parses a reply frame, returning the block's op2 as the address and
// the TLV/status payload as the data. ok is false for a non-frame.
func (c *Morningstar) DecodeRead(reply []byte) (int64, []byte, bool) {
	if !c.isFrame(reply) || len(reply) < 10 {
		return 0, nil, false
	}
	op2 := reply[7]
	data := append([]byte(nil), reply[8:len(reply)-2]...)
	return int64(op2), data, true
}

// BuildWrite returns nil: writes are not implemented.
func (c *Morningstar) BuildWrite(addr int64, data []byte) []byte { return nil }

// BuildHandshake returns nil: no pre-write handshake is required.
func (c *Morningstar) BuildHandshake() [][]byte { return nil }

// checksum is the Morningstar trailer: XOR of all preceding bytes, masked to 7
// bits.
func (c *Morningstar) checksum(b []byte) byte {
	if len(b) == 0 {
		return 0
	}
	ck := b[0]
	for _, x := range b[1:] {
		ck ^= x
	}
	return ck & 0x7F
}

// buildRequest frames a read request: class 0x00, the given op2, eight zero
// bytes of payload as the editor sends them, checksum + F7.
func (c *Morningstar) buildRequest(op2 byte) []byte {
	body := []byte{0xF0}
	body = append(body, c.mfg...)
	body = append(body, c.model, 0x00, msClassRequest, op2)
	body = append(body, make([]byte, 8)...)
	return append(body, c.checksum(body), 0xF7)
}

// isFrame reports whether f is a SysEx frame for this codec's mfg + model.
func (c *Morningstar) isFrame(f []byte) bool {
	if len(f) < 9 || f[0] != 0xF0 || f[4] != c.model {
		return false
	}
	for i, m := range c.mfg {
		if f[1+i] != m {
			return false
		}
	}
	return true
}

// TLVRecord is one 7F <id> <len> <value> entry inside a Morningstar data block.
type TLVRecord struct {
	ID    byte
	Value []byte
}

// ParseTLV walks a data-block payload of 7F-delimited records. It is exported so
// callers (the engine / a monitor) can decode the streamed data blocks.
func ParseTLV(p []byte) []TLVRecord {
	var recs []TLVRecord
	for i := 0; i+2 < len(p); {
		if p[i] != 0x7F {
			i++
			continue
		}
		id, n := p[i+1], int(p[i+2])
		end := i + 3 + n
		if end > len(p) {
			break
		}
		recs = append(recs, TLVRecord{ID: id, Value: append([]byte(nil), p[i+3:end]...)})
		i = end
	}
	return recs
}
