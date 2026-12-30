package meter

import (
	"bytes"
	"encoding/binary"
	"io"
)

// maxHello is how many bytes a client's first TLS message may take, with its
// record headers. Clients send about 2 kB, most of it a key.
const maxHello = 16 << 10

// encryptedHello is the TLS extension with a hello inside the hello. Browsers
// also send it empty of meaning, and nobody but the far end can tell. No tool
// that fetches packages does, so every one is refused.
const encryptedHello = 0xfe0d

// readHello reads the first TLS message of a client, which has to be a
// ClientHello, and returns the server name in it. raw is what it read, byte for
// byte, and what comes behind the message is still in from.
//
// TLS lets a client cut the message into any number of records, and the network
// cuts those into packets. So the message counts, and not what comes at once.
func readHello(from io.Reader) (raw []byte, name string, err error) {
	var read bytes.Buffer
	take := func(n int) ([]byte, error) {
		if read.Len()+n > maxHello {
			return nil, refuse("a TLS hello of more than %d bytes", maxHello)
		}
		_, err := io.CopyN(&read, from, int64(n))
		return read.Bytes()[max(0, read.Len()-n):], err
	}
	var msg []byte
	for {
		head, err := take(5)
		if err != nil {
			return nil, "", err
		}
		size := int(binary.BigEndian.Uint16(head[3:]))
		if head[0] != 22 || head[1] != 3 || size == 0 {
			return nil, "", refuse("a tunnel that does not start with TLS")
		}
		part, err := take(size)
		if err != nil {
			return nil, "", err
		}
		msg = append(msg, part...)
		if msg[0] != 1 {
			return nil, "", refuse("a tunnel that does not start with a TLS hello")
		}
		if len(msg) < 4 {
			continue
		}
		body := msg[4:]
		switch want := int(msg[1])<<16 | int(msg[2])<<8 | int(msg[3]); {
		case want > maxHello:
			return nil, "", refuse("a TLS hello of more than %d bytes", maxHello)
		case len(body) > want:
			// The far end could read a second hello in the rest.
			return nil, "", refuse("a TLS hello with more in its last record")
		case len(body) == want:
			name, err := serverName(body)
			return read.Bytes(), name, err
		}
	}
}

// serverName finds the one server name in a ClientHello. It refuses a hello
// that two programs could read in two ways.
func serverName(hello []byte) (string, error) {
	in := fields{rest: hello}
	in.take(2 + 32) // version, random
	in.list(1)      // session
	in.list(2)      // ciphers
	in.list(1)      // compression
	var extensions fields
	if len(in.rest) > 0 { // very old clients end here
		extensions.rest = in.list(2)
	}
	in.end()
	name, hidden := "", false
	seen := map[int]bool{}
	for len(extensions.rest) > 0 && !extensions.bad {
		kind := extensions.number(2)
		data := fields{rest: extensions.list(2)}
		in.bad = in.bad || seen[kind]
		seen[kind] = true
		if kind == encryptedHello {
			hidden = true
		}
		if kind != 0 { // server_name
			continue
		}
		names := fields{rest: data.list(2)}
		data.end()
		hostType := names.number(1)
		name = string(names.list(2))
		names.end()
		in.bad = in.bad || data.bad || names.bad || hostType != 0
	}
	switch {
	case in.bad || extensions.bad:
		return "", refuse("a TLS hello that cannot be read")
	case hidden:
		return "", refuse("a TLS hello with an encrypted part, which can hold another server name")
	case name == "":
		return "", refuse("a TLS hello without a server name")
	}
	return name, nil
}

// fields reads the parts of a TLS message one by one. Once a part is not
// there, bad is set, and everything after it is empty.
type fields struct {
	rest []byte
	bad  bool
}

func (f *fields) take(n int) []byte {
	if n > len(f.rest) {
		f.bad, f.rest = true, nil
		return nil
	}
	part := f.rest[:n]
	f.rest = f.rest[n:]
	return part
}

// number reads a number of size bytes.
func (f *fields) number(size int) (n int) {
	for _, b := range f.take(size) {
		n = n<<8 | int(b)
	}
	return n
}

// list reads a part that comes behind its own length of size bytes.
func (f *fields) list(size int) []byte { return f.take(f.number(size)) }

// end says that nothing more may come.
func (f *fields) end() { f.bad = f.bad || len(f.rest) > 0 }
