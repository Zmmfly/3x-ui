// Package testwire provides a loopback Telegram DC and client for MTProto integration tests.
package testwire

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	utls "github.com/refraction-networking/utls"
)

// ErrNoReply follows an authenticated FakeTLS handshake and a sent req_pq_multi.
var ErrNoReply = errors.New("reading MTProto resPQ")

// Request sends req_pq_multi and returns the DC marker from the matching resPQ response.
func Request(ctx context.Context, addr, secret string) (string, error) {
	decoded, err := hex.DecodeString(secret)
	if err != nil || len(decoded) <= 17 || decoded[0] != 0xee {
		return "", fmt.Errorf("invalid FakeTLS fixture secret")
	}
	conn, err := (&net.Dialer{Timeout: time.Second}).DialContext(ctx, "tcp", addr)
	if err != nil {
		return "", err
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(4 * time.Second)); err != nil {
		return "", err
	}
	key := decoded[1:17]
	if err := hello(conn, string(decoded[17:]), key); err != nil {
		return "", fmt.Errorf("FakeTLS handshake: %w", err)
	}
	records := &recordStream{wire: conn}
	stream, err := obfuscate(records, key, true)
	if err != nil {
		return "", err
	}
	var nonce [16]byte
	rand.Read(nonce[:])
	request := binary.LittleEndian.AppendUint32(nil, reqPQ)
	request = append(request, nonce[:]...)
	if err := writeMessage(stream, request, false); err != nil {
		return "", err
	}
	response, err := readMessage(stream)
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrNoReply, err)
	}
	if len(response) < 36 || binary.LittleEndian.Uint32(response) != resPQ || !bytes.Equal(response[4:20], nonce[:]) {
		return "", errors.New("DC returned an invalid resPQ or the wrong client nonce")
	}
	return strings.TrimRight(string(response[20:36]), "\x00"), nil
}

// Use a TLS library to create the actual ClientHello. MTProxy authenticates
// the full record with its random field zeroed and the little-endian timestamp.
func hello(conn net.Conn, host string, key []byte) error {
	client := utls.UClient(conn, &utls.Config{ServerName: host}, utls.HelloChrome_106_Shuffle)
	if err := client.BuildHandshakeState(); err != nil {
		return err
	}
	hello := record(0x16, 1, client.HandshakeState.Hello.Raw)
	random := hello[11:43]
	clear(random)
	mac := hmac.New(sha256.New, key)
	mac.Write(hello)
	copy(random, mac.Sum(nil))
	binary.LittleEndian.PutUint32(random[28:], binary.LittleEndian.Uint32(random[28:])^uint32(time.Now().Unix()))
	if _, err := conn.Write(hello); err != nil {
		return err
	}
	var transcript []byte
	for _, expected := range []byte{0x16, 0x14, 0x17} {
		record, err := readRecord(conn)
		if err != nil {
			return err
		}
		if record[0] != expected {
			return fmt.Errorf("expected TLS record %x, got %x", expected, record[0])
		}
		transcript = append(transcript, record...)
	}
	if len(transcript) < 43 {
		return errors.New("truncated MTProxy ServerHello")
	}
	serverMAC := slices.Clone(transcript[11:43])
	clear(transcript[11:43])
	mac.Reset()
	mac.Write(random)
	mac.Write(transcript)
	if !hmac.Equal(serverMAC, mac.Sum(nil)) {
		return errors.New("MTProxy ServerHello authentication failed")
	}
	return nil
}

func record(typ, minor byte, payload []byte) []byte {
	frame := binary.BigEndian.AppendUint16([]byte{typ, 3, minor}, uint16(len(payload)))
	return append(frame, payload...)
}

func readRecord(r io.Reader) ([]byte, error) {
	var header [5]byte
	if _, err := io.ReadFull(r, header[:]); err != nil {
		return nil, err
	}
	frame := make([]byte, 5+int(binary.BigEndian.Uint16(header[3:])))
	copy(frame, header[:])
	_, err := io.ReadFull(r, frame[5:])
	return frame, err
}

type recordStream struct {
	wire io.ReadWriter
	body bytes.Reader
}

func (r *recordStream) Read(p []byte) (int, error) {
	for r.body.Len() == 0 {
		record, err := readRecord(r.wire)
		if err != nil {
			return 0, err
		}
		if record[0] == 0x17 {
			r.body.Reset(record[5:])
		}
	}
	return r.body.Read(p)
}

func (r *recordStream) Write(p []byte) (int, error) {
	if _, err := r.wire.Write(record(0x17, 3, p)); err != nil {
		return 0, err
	}
	return len(p), nil
}

// Telegram's obfuscated2 header establishes two independent AES-CTR streams.
// A client mixes the proxy secret into both keys. A DC receives an unkeyed
// header sent by mtg. Only the initiator's stream consumes the 64-byte header.
func obfuscate(wire io.ReadWriter, secret []byte, initiate bool) (io.ReadWriter, error) {
	var header [64]byte
	if initiate {
		rand.Read(header[:])
		copy(header[56:60], []byte{0xdd, 0xdd, 0xdd, 0xdd})
		binary.LittleEndian.PutUint16(header[60:62], 2)
	} else if _, err := io.ReadFull(wire, header[:]); err != nil {
		return nil, err
	}
	makeStream := func(material []byte) cipher.Stream {
		key := material[:32]
		if len(secret) > 0 {
			digest := sha256.New()
			digest.Write(key)
			digest.Write(secret)
			key = digest.Sum(nil)
		}
		block, _ := aes.NewCipher(key)
		return cipher.NewCTR(block, material[32:48])
	}
	backward := slices.Clone(header[8:56])
	slices.Reverse(backward)
	forward, reverse := makeStream(header[8:56]), makeStream(backward)
	encrypted := header
	forward.XORKeyStream(encrypted[:], header[:])
	if initiate {
		copy(header[56:], encrypted[56:])
		if _, err := wire.Write(header[:]); err != nil {
			return nil, err
		}
	} else if binary.LittleEndian.Uint32(encrypted[56:60]) != 0xdddddddd || binary.LittleEndian.Uint16(encrypted[60:62]) != 2 {
		return nil, errors.New("expected obfuscated2 padded-intermediate connection to DC 2")
	}
	tx, rx := forward, reverse
	if !initiate {
		tx, rx = reverse, forward
	}
	return struct {
		io.Reader
		io.Writer
	}{&cipher.StreamReader{S: rx, R: wire}, &cipher.StreamWriter{S: tx, W: wire}}, nil
}

const (
	reqPQ = 0xbe7e8ef1
	resPQ = 0x05162463
)

// Unencrypted MTProto envelope inside one padded-intermediate frame. The
// request needs no Telegram login, auth key, or access to Telegram's network.
func writeMessage(w io.Writer, body []byte, server bool) error {
	// auth_key_id = 0, timestamp-based message_id, TL data length, TL body.
	now := time.Now()
	fraction := (uint64(now.Nanosecond()) << 32) / 1_000_000_000
	id := (uint64(now.Unix()) << 32) | (fraction &^ 3)
	if server {
		id |= 1
	}
	frame := binary.LittleEndian.AppendUint32(nil, uint32(20+len(body)))
	frame = binary.LittleEndian.AppendUint64(frame, 0)
	frame = binary.LittleEndian.AppendUint64(frame, id)
	frame = binary.LittleEndian.AppendUint32(frame, uint32(len(body)))
	frame = append(frame, body...)
	_, err := w.Write(frame)
	return err
}

func readMessage(r io.Reader) ([]byte, error) {
	var length uint32
	if err := binary.Read(r, binary.LittleEndian, &length); err != nil {
		return nil, err
	}
	if length < 20 || length > 512 {
		return nil, fmt.Errorf("invalid MTProto test frame length %d", length)
	}
	frame := make([]byte, length)
	if _, err := io.ReadFull(r, frame); err != nil {
		return nil, err
	}
	n := binary.LittleEndian.Uint32(frame[16:20])
	if binary.LittleEndian.Uint64(frame[:8]) != 0 || n > length-20 {
		return nil, errors.New("invalid MTProto plaintext envelope")
	}
	return frame[20 : 20+n], nil
}

// StartExit starts a loopback HTTP CONNECT proxy and Telegram DC that returns
// marker in the server nonce of a valid req_pq_multi response.
func StartExit(t testing.TB, marker string) int {
	t.Helper()
	if marker == "" || len(marker) > 16 {
		t.Fatalf("MTProto test DC marker must fit in a 16-byte nonce: %q", marker)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, port, err := net.SplitHostPort(r.Host)
		if err != nil || port != "443" || r.Method != http.MethodConnect {
			http.Error(w, "expected CONNECT to a Telegram DC", http.StatusBadRequest)
			return
		}
		conn, tunnel, err := http.NewResponseController(w).Hijack()
		if err != nil {
			return
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
		if _, err := tunnel.WriteString("HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil || tunnel.Flush() != nil {
			return
		}
		wire := struct {
			io.Reader
			io.Writer
		}{tunnel.Reader, conn}
		stream, err := obfuscate(wire, nil, false)
		if err != nil {
			return
		}
		body, err := readMessage(stream)
		if err != nil || len(body) != 20 || binary.LittleEndian.Uint32(body) != reqPQ {
			return
		}
		// resPQ#05162463 nonce:int128 server_nonce:int128 pq:bytes
		// server_public_key_fingerprints:Vector<long> = ResPQ.
		reply := binary.LittleEndian.AppendUint32(nil, resPQ)
		reply = append(reply, body[4:20]...)
		var serverNonce [16]byte
		copy(serverNonce[:], marker)
		reply = append(reply, serverNonce[:]...)
		reply = append(reply, 2, 1, 67, 0) // TL bytes encoding pq = 17 * 19
		reply = binary.LittleEndian.AppendUint32(reply, 0x1cb5c415)
		reply = binary.LittleEndian.AppendUint32(reply, 0)
		_ = writeMessage(stream, reply, true)
	}))
	t.Cleanup(server.Close)
	return server.Listener.Addr().(*net.TCPAddr).Port
}
