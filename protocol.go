package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"time"
)

// Network magic bytes
var (
	MainnetMagic = [4]byte{0xb5, 0x0c, 0x07, 0x02}
	TestnetMagic = [4]byte{0xa7, 0x23, 0xe1, 0x6c}
	RegtestMagic = [4]byte{0x81, 0x1d, 0x21, 0xf6}
)

// Default ports
const (
	MainnetPort = 8234
	TestnetPort = 18234
	RegtestPort = 18345
)

// Protocol versions
const (
	ProtocolVersion     = 170150 // NU6.2 (mainnet activation height 296000)
	InitProtoVersion    = 209
	MinPeerProtoVersion = 170002
)

// Service flags
const (
	NodeNetwork uint64 = 1 << 0 // NODE_NETWORK
	NodeBloom   uint64 = 1 << 2 // NODE_BLOOM
)

// Message header constants
const (
	MessageStartSize = 4
	CommandSize      = 12
	MessageSizeSize  = 4
	ChecksumSize     = 4
	HeaderSize       = 24
	MaxMessageSize   = 4 * 1024 * 1024 // 4MB max message
)

// Command names
const (
	CmdVersion = "version"
	CmdVerack  = "verack"
	CmdPing    = "ping"
	CmdPong    = "pong"
)

// MessageHeader represents a P2P message header
type MessageHeader struct {
	Magic       [4]byte
	Command     [12]byte
	PayloadSize uint32
	Checksum    [4]byte
}

// NetAddress represents a network address in the protocol
type NetAddress struct {
	Time     uint32 // Not present in version message
	Services uint64
	IP       [16]byte // IPv6 or IPv4-mapped IPv6
	Port     uint16   // Big-endian in protocol
}

// VersionMessage represents a version handshake message
type VersionMessage struct {
	Version     int32
	Services    uint64
	Timestamp   int64
	AddrRecv    NetAddress
	AddrFrom    NetAddress
	Nonce       uint64
	UserAgent   string
	StartHeight int32
	Relay       bool
}

// calculateChecksum computes double SHA256 checksum
func calculateChecksum(payload []byte) [4]byte {
	hash1 := sha256.Sum256(payload)
	hash2 := sha256.Sum256(hash1[:])
	var checksum [4]byte
	copy(checksum[:], hash2[:4])
	return checksum
}

// makeCommand creates a null-padded command string
func makeCommand(cmd string) [12]byte {
	var command [12]byte
	copy(command[:], cmd)
	return command
}

// parseCommand extracts command string from null-padded bytes
func parseCommand(cmd [12]byte) string {
	n := bytes.IndexByte(cmd[:], 0)
	if n == -1 {
		return string(cmd[:])
	}
	return string(cmd[:n])
}

// writeMessage writes a P2P message to the connection
func writeMessage(w io.Writer, magic [4]byte, command string, payload []byte) error {
	header := MessageHeader{
		Magic:       magic,
		Command:     makeCommand(command),
		PayloadSize: uint32(len(payload)),
		Checksum:    calculateChecksum(payload),
	}

	if err := binary.Write(w, binary.LittleEndian, header.Magic); err != nil {
		return err
	}
	if err := binary.Write(w, binary.LittleEndian, header.Command); err != nil {
		return err
	}
	if err := binary.Write(w, binary.LittleEndian, header.PayloadSize); err != nil {
		return err
	}
	if err := binary.Write(w, binary.LittleEndian, header.Checksum); err != nil {
		return err
	}

	if len(payload) > 0 {
		if _, err := w.Write(payload); err != nil {
			return err
		}
	}

	return nil
}

// readMessage reads a P2P message from the connection
func readMessage(r io.Reader, magic [4]byte) (string, []byte, error) {
	var header MessageHeader

	if err := binary.Read(r, binary.LittleEndian, &header.Magic); err != nil {
		return "", nil, err
	}
	if err := binary.Read(r, binary.LittleEndian, &header.Command); err != nil {
		return "", nil, err
	}
	if err := binary.Read(r, binary.LittleEndian, &header.PayloadSize); err != nil {
		return "", nil, err
	}
	if err := binary.Read(r, binary.LittleEndian, &header.Checksum); err != nil {
		return "", nil, err
	}

	if header.Magic != magic {
		return "", nil, fmt.Errorf("invalid magic: got %x, want %x", header.Magic, magic)
	}

	if header.PayloadSize > MaxMessageSize {
		return "", nil, fmt.Errorf("message too large: %d bytes", header.PayloadSize)
	}

	payload := make([]byte, header.PayloadSize)
	if header.PayloadSize > 0 {
		if _, err := io.ReadFull(r, payload); err != nil {
			return "", nil, err
		}
	}

	checksum := calculateChecksum(payload)
	if checksum != header.Checksum {
		return "", nil, fmt.Errorf("invalid checksum")
	}

	return parseCommand(header.Command), payload, nil
}

// writeVarInt writes a variable-length integer
func writeVarInt(w io.Writer, val uint64) error {
	if val < 0xfd {
		return binary.Write(w, binary.LittleEndian, uint8(val))
	} else if val <= 0xffff {
		if err := binary.Write(w, binary.LittleEndian, uint8(0xfd)); err != nil {
			return err
		}
		return binary.Write(w, binary.LittleEndian, uint16(val))
	} else if val <= 0xffffffff {
		if err := binary.Write(w, binary.LittleEndian, uint8(0xfe)); err != nil {
			return err
		}
		return binary.Write(w, binary.LittleEndian, uint32(val))
	}
	if err := binary.Write(w, binary.LittleEndian, uint8(0xff)); err != nil {
		return err
	}
	return binary.Write(w, binary.LittleEndian, val)
}

// writeVarString writes a variable-length string
func writeVarString(w io.Writer, s string) error {
	if err := writeVarInt(w, uint64(len(s))); err != nil {
		return err
	}
	_, err := w.Write([]byte(s))
	return err
}

// readVarString reads a variable-length string
func readVarString(r io.Reader) (string, error) {
	var first uint8
	if err := binary.Read(r, binary.LittleEndian, &first); err != nil {
		return "", err
	}

	var length uint64
	switch first {
	case 0xfd:
		var val uint16
		if err := binary.Read(r, binary.LittleEndian, &val); err != nil {
			return "", err
		}
		length = uint64(val)
	case 0xfe:
		var val uint32
		if err := binary.Read(r, binary.LittleEndian, &val); err != nil {
			return "", err
		}
		length = uint64(val)
	case 0xff:
		if err := binary.Read(r, binary.LittleEndian, &length); err != nil {
			return "", err
		}
	default:
		length = uint64(first)
	}

	if length > 256 {
		return "", fmt.Errorf("string too long: %d", length)
	}
	buf := make([]byte, length)
	if _, err := io.ReadFull(r, buf); err != nil {
		return "", err
	}
	return string(buf), nil
}

// ipToBytes converts an IP address to 16-byte format
func ipToBytes(ip net.IP) [16]byte {
	var result [16]byte
	ip4 := ip.To4()
	if ip4 != nil {
		// IPv4-mapped IPv6 address: ::ffff:x.x.x.x
		result[10] = 0xff
		result[11] = 0xff
		copy(result[12:], ip4)
	} else {
		copy(result[:], ip.To16())
	}
	return result
}

// encodeVersionMessage serializes a version message
func encodeVersionMessage(msg *VersionMessage) ([]byte, error) {
	var buf bytes.Buffer

	if err := binary.Write(&buf, binary.LittleEndian, msg.Version); err != nil {
		return nil, err
	}
	if err := binary.Write(&buf, binary.LittleEndian, msg.Services); err != nil {
		return nil, err
	}
	if err := binary.Write(&buf, binary.LittleEndian, msg.Timestamp); err != nil {
		return nil, err
	}
	if err := binary.Write(&buf, binary.LittleEndian, msg.AddrRecv.Services); err != nil {
		return nil, err
	}
	if err := binary.Write(&buf, binary.LittleEndian, msg.AddrRecv.IP); err != nil {
		return nil, err
	}
	if err := binary.Write(&buf, binary.BigEndian, msg.AddrRecv.Port); err != nil {
		return nil, err
	}
	if err := binary.Write(&buf, binary.LittleEndian, msg.AddrFrom.Services); err != nil {
		return nil, err
	}
	if err := binary.Write(&buf, binary.LittleEndian, msg.AddrFrom.IP); err != nil {
		return nil, err
	}
	if err := binary.Write(&buf, binary.BigEndian, msg.AddrFrom.Port); err != nil {
		return nil, err
	}
	if err := binary.Write(&buf, binary.LittleEndian, msg.Nonce); err != nil {
		return nil, err
	}
	if err := writeVarString(&buf, msg.UserAgent); err != nil {
		return nil, err
	}
	if err := binary.Write(&buf, binary.LittleEndian, msg.StartHeight); err != nil {
		return nil, err
	}
	if msg.Relay {
		if err := binary.Write(&buf, binary.LittleEndian, uint8(1)); err != nil {
			return nil, err
		}
	} else {
		if err := binary.Write(&buf, binary.LittleEndian, uint8(0)); err != nil {
			return nil, err
		}
	}

	return buf.Bytes(), nil
}

// decodeVersionMessage deserializes a version message
func decodeVersionMessage(data []byte) (*VersionMessage, error) {
	r := bytes.NewReader(data)
	msg := &VersionMessage{}

	if err := binary.Read(r, binary.LittleEndian, &msg.Version); err != nil {
		return nil, err
	}
	if err := binary.Read(r, binary.LittleEndian, &msg.Services); err != nil {
		return nil, err
	}
	if err := binary.Read(r, binary.LittleEndian, &msg.Timestamp); err != nil {
		return nil, err
	}
	if err := binary.Read(r, binary.LittleEndian, &msg.AddrRecv.Services); err != nil {
		return nil, err
	}
	if err := binary.Read(r, binary.LittleEndian, &msg.AddrRecv.IP); err != nil {
		return nil, err
	}
	if err := binary.Read(r, binary.BigEndian, &msg.AddrRecv.Port); err != nil {
		return nil, err
	}
	if err := binary.Read(r, binary.LittleEndian, &msg.AddrFrom.Services); err != nil {
		return nil, err
	}
	if err := binary.Read(r, binary.LittleEndian, &msg.AddrFrom.IP); err != nil {
		return nil, err
	}
	if err := binary.Read(r, binary.BigEndian, &msg.AddrFrom.Port); err != nil {
		return nil, err
	}
	if err := binary.Read(r, binary.LittleEndian, &msg.Nonce); err != nil {
		return nil, err
	}
	var err error
	msg.UserAgent, err = readVarString(r)
	if err != nil {
		return nil, err
	}
	if err := binary.Read(r, binary.LittleEndian, &msg.StartHeight); err != nil {
		return nil, err
	}
	if r.Len() > 0 {
		var relay uint8
		if err := binary.Read(r, binary.LittleEndian, &relay); err != nil {
			return nil, err
		}
		msg.Relay = relay != 0
	}

	return msg, nil
}

// P2PNode represents a connection to a P2P node
type P2PNode struct {
	conn       net.Conn
	magic      [4]byte
	version    *VersionMessage
	userAgent  string
	localAddr  net.IP
	localPort  uint16
}

// NewP2PNode creates a new P2P node connection
func NewP2PNode(magic [4]byte, userAgent string) *P2PNode {
	return &P2PNode{
		magic:     magic,
		userAgent: userAgent,
		localPort: MainnetPort,
	}
}

// Connect establishes a connection to a peer
func (n *P2PNode) Connect(addr string, timeout time.Duration) error {
	conn, err := net.DialTimeout("tcp", addr, timeout)
	if err != nil {
		return err
	}
	n.conn = conn

	localAddr := conn.LocalAddr().(*net.TCPAddr)
	n.localAddr = localAddr.IP

	return nil
}

// Close closes the connection
func (n *P2PNode) Close() error {
	if n.conn != nil {
		return n.conn.Close()
	}
	return nil
}

// Handshake performs the version handshake
func (n *P2PNode) Handshake(timeout time.Duration) (*VersionMessage, error) {
	n.conn.SetDeadline(time.Now().Add(timeout))
	defer n.conn.SetDeadline(time.Time{})

	remoteAddr := n.conn.RemoteAddr().(*net.TCPAddr)

	verMsg := &VersionMessage{
		Version:   ProtocolVersion,
		Services:  NodeNetwork,
		Timestamp: time.Now().Unix(),
		AddrRecv: NetAddress{
			Services: NodeNetwork,
			IP:       ipToBytes(remoteAddr.IP),
			Port:     uint16(remoteAddr.Port),
		},
		AddrFrom: NetAddress{
			Services: NodeNetwork,
			IP:       ipToBytes(n.localAddr),
			Port:     n.localPort,
		},
		Nonce:       uint64(time.Now().UnixNano()),
		UserAgent:   n.userAgent,
		StartHeight: 0,
		Relay:       true,
	}

	payload, err := encodeVersionMessage(verMsg)
	if err != nil {
		return nil, fmt.Errorf("encode version: %w", err)
	}

	if err := writeMessage(n.conn, n.magic, CmdVersion, payload); err != nil {
		return nil, fmt.Errorf("send version: %w", err)
	}

	cmd, data, err := readMessage(n.conn, n.magic)
	if err != nil {
		return nil, fmt.Errorf("read version response: %w", err)
	}

	if cmd != CmdVersion {
		return nil, fmt.Errorf("expected version, got %s", cmd)
	}

	peerVersion, err := decodeVersionMessage(data)
	if err != nil {
		return nil, fmt.Errorf("decode version: %w", err)
	}

	if err := writeMessage(n.conn, n.magic, CmdVerack, nil); err != nil {
		return nil, fmt.Errorf("send verack: %w", err)
	}

	for {
		cmd, _, err := readMessage(n.conn, n.magic)
		if err != nil {
			return nil, fmt.Errorf("read verack: %w", err)
		}
		if cmd == CmdVerack {
			break
		}
	}

	n.version = peerVersion
	return peerVersion, nil
}
