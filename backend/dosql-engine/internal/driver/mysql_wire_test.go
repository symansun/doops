package driver

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/user/doops/dosql-engine/internal/cred"
)

// fakeMySQLServer speaks the minimal MySQL v10 wire protocol so we can exercise
// the REAL go-sql-driver/mysql client without Docker and assert exact SQL sent
// on the wire (SET SESSION TRANSACTION READ ONLY, START TRANSACTION READ ONLY,
// SQL-08 zero-DDL LedgerState, and NULL/typed row scanning).
type fakeMySQLServer struct {
	ln      net.Listener
	mu      sync.Mutex
	queries []string
}

func startFakeMySQLServer(t *testing.T) *fakeMySQLServer {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen fake mysql: %v", err)
	}
	s := &fakeMySQLServer{ln: ln}
	go s.acceptLoop()
	t.Cleanup(func() { _ = ln.Close() })
	return s
}

func (s *fakeMySQLServer) port() int {
	return s.ln.Addr().(*net.TCPAddr).Port
}

func (s *fakeMySQLServer) recordedQueries() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, len(s.queries))
	copy(out, s.queries)
	return out
}

func (s *fakeMySQLServer) acceptLoop() {
	for {
		conn, err := s.ln.Accept()
		if err != nil {
			return
		}
		go s.handleConn(conn)
	}
}

func (s *fakeMySQLServer) handleConn(conn net.Conn) {
	defer conn.Close()
	r := bufio.NewReader(conn)

	// 1. Send Initial Handshake v10 packet (seq=0)
	var hs bytes.Buffer
	hs.WriteByte(10)                  // protocol version 10
	hs.WriteString("8.0.45-fake\x00") // server version
	_ = binary.Write(&hs, binary.LittleEndian, uint32(1))
	hs.Write([]byte("12345678")) // auth-plugin-data-part-1
	hs.WriteByte(0)              // filler
	// capability flags lower 2 bytes: CLIENT_PROTOCOL_41 (0x0200) | CLIENT_SECURE_CONNECTION (0x8000) | CLIENT_CONNECT_WITH_DB (0x0008) | CLIENT_LONG_FLAG (0x0004)
	_ = binary.Write(&hs, binary.LittleEndian, uint16(0x820c))
	hs.WriteByte(0x21)                                         // utf8_general_ci
	_ = binary.Write(&hs, binary.LittleEndian, uint16(0x0002)) // SERVER_STATUS_AUTOCOMMIT
	_ = binary.Write(&hs, binary.LittleEndian, uint16(0x0008)) // CLIENT_PLUGIN_AUTH (high)
	hs.WriteByte(21)                                           // auth plugin data len
	hs.Write(make([]byte, 10))                                 // reserved
	hs.Write([]byte("123456789012\x00"))                       // auth-plugin-data-part-2
	hs.WriteString("mysql_native_password\x00")
	if err := writeMySQLPacket(conn, 0, hs.Bytes()); err != nil {
		return
	}

	// 2. Read HandshakeResponse41 (seq=1) and reply OK (seq=2)
	if _, _, err := readMySQLPacket(r); err != nil {
		return
	}
	if err := writeMySQLPacket(conn, 2, []byte{0x00, 0x00, 0x00, 0x02, 0x00, 0x00, 0x00}); err != nil {
		return
	}

	// 3. Command loop
	for {
		payload, seq, err := readMySQLPacket(r)
		if err != nil || len(payload) == 0 {
			return
		}
		cmd := payload[0]
		switch cmd {
		case 0x01: // COM_QUIT
			return
		case 0x0e: // COM_PING
			_ = writeMySQLPacket(conn, seq+1, []byte{0x00, 0x00, 0x00, 0x02, 0x00, 0x00, 0x00})
		case 0x03: // COM_QUERY
			q := strings.TrimSpace(string(payload[1:]))
			s.mu.Lock()
			s.queries = append(s.queries, q)
			s.mu.Unlock()
			s.replyQuery(conn, seq+1, q)
		default:
			_ = writeMySQLPacket(conn, seq+1, []byte{0x00, 0x00, 0x00, 0x02, 0x00, 0x00, 0x00})
		}
	}
}

func (s *fakeMySQLServer) replyQuery(conn net.Conn, seq byte, q string) {
	upper := strings.ToUpper(q)
	switch {
	case strings.HasPrefix(upper, "SET "),
		strings.HasPrefix(upper, "START TRANSACTION"),
		strings.HasPrefix(upper, "BEGIN"),
		strings.HasPrefix(upper, "ROLLBACK"),
		strings.HasPrefix(upper, "COMMIT"):
		_ = writeMySQLPacket(conn, seq, []byte{0x00, 0x00, 0x00, 0x02, 0x00, 0x00, 0x00})
	case strings.Contains(upper, "SELECT VERSION(), DATABASE()"):
		writeTextResultSet(conn, seq, []string{"VERSION()", "DATABASE()"}, [][]*string{
			{strPtr("8.0.45-fake"), strPtr("campus_agent")},
		})
	case strings.Contains(upper, "THREADS_CONNECTED"):
		writeTextResultSet(conn, seq, []string{"Variable_name", "Value"}, [][]*string{
			{strPtr("Threads_connected"), strPtr("7")},
		})
	case strings.Contains(upper, "_DOSQL_SCHEMA_MIGRATIONS") && strings.Contains(upper, "INFORMATION_SCHEMA.TABLES"):
		// Simulate clean database where ledger table does not exist yet (SQL-08).
		writeTextResultSet(conn, seq, []string{"cnt"}, [][]*string{
			{strPtr("0")},
		})
	case strings.Contains(upper, "SELECT ID, NOTE FROM ITEMS"):
		writeTextResultSet(conn, seq, []string{"id", "note"}, [][]*string{
			{strPtr("1"), strPtr("alpha")},
			{strPtr("2"), nil}, // real SQL NULL!
			{strPtr("3"), strPtr("gamma")},
		})
	default:
		_ = writeMySQLPacket(conn, seq, []byte{0x00, 0x00, 0x00, 0x02, 0x00, 0x00, 0x00})
	}
}

func strPtr(s string) *string { return &s }

func readMySQLPacket(r *bufio.Reader) ([]byte, byte, error) {
	var hdr [4]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return nil, 0, err
	}
	length := int(hdr[0]) | int(hdr[1])<<8 | int(hdr[2])<<16
	payload := make([]byte, length)
	if _, err := io.ReadFull(r, payload); err != nil {
		return nil, 0, err
	}
	return payload, hdr[3], nil
}

func writeMySQLPacket(w io.Writer, seq byte, payload []byte) error {
	l := len(payload)
	hdr := []byte{byte(l), byte(l >> 8), byte(l >> 16), seq}
	if _, err := w.Write(hdr); err != nil {
		return err
	}
	_, err := w.Write(payload)
	return err
}

func writeLenEncStr(buf *bytes.Buffer, s string) {
	buf.WriteByte(byte(len(s)))
	buf.WriteString(s)
}

func writeColumnDef(conn net.Conn, seq byte, name string) {
	var b bytes.Buffer
	writeLenEncStr(&b, "def")
	writeLenEncStr(&b, "")
	writeLenEncStr(&b, "")
	writeLenEncStr(&b, "")
	writeLenEncStr(&b, name)
	writeLenEncStr(&b, name)
	b.WriteByte(0x0c)
	_ = binary.Write(&b, binary.LittleEndian, uint16(33))  // utf8
	_ = binary.Write(&b, binary.LittleEndian, uint32(255)) // col len
	b.WriteByte(0xfd)                                      // MYSQL_TYPE_VAR_STRING
	_ = binary.Write(&b, binary.LittleEndian, uint16(0))
	b.WriteByte(0)
	b.Write([]byte{0, 0})
	_ = writeMySQLPacket(conn, seq, b.Bytes())
}

func writeTextResultSet(conn net.Conn, seq byte, cols []string, rows [][]*string) {
	_ = writeMySQLPacket(conn, seq, []byte{byte(len(cols))})
	seq++
	for _, c := range cols {
		writeColumnDef(conn, seq, c)
		seq++
	}
	// EOF packet
	_ = writeMySQLPacket(conn, seq, []byte{0xfe, 0x00, 0x00, 0x02, 0x00})
	seq++
	for _, row := range rows {
		var b bytes.Buffer
		for _, cell := range row {
			if cell == nil {
				b.WriteByte(0xfb) // NULL
			} else {
				writeLenEncStr(&b, *cell)
			}
		}
		_ = writeMySQLPacket(conn, seq, b.Bytes())
		seq++
	}
	// Final EOF packet
	_ = writeMySQLPacket(conn, seq, []byte{0xfe, 0x00, 0x00, 0x02, 0x00})
}

func TestMySQLDriverEnforcesReadOnlyTxPreservesNullAndSQL08ZeroDDL(t *testing.T) {
	srv := startFakeMySQLServer(t)
	target := &cred.Target{
		Engine:   "mysql",
		Host:     "127.0.0.1",
		Port:     srv.port(),
		User:     "ro_user",
		Password: "secret",
		Database: "campus_agent",
		SSLMode:  "false",
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	eng, err := Open(ctx, target, "campus_agent", 5*time.Second)
	if err != nil {
		t.Fatalf("Open fake mysql: %v", err)
	}
	defer eng.Close()

	// 1. Ping verifies real protocol handshake & version/connection readback.
	ping, err := eng.Ping(ctx)
	if err != nil {
		t.Fatalf("Ping: %v", err)
	}
	if ping.Version != "8.0.45-fake" || ping.CurrentDB != "campus_agent" || ping.ActiveConn != 7 {
		t.Fatalf("unexpected PingInfo: %+v", ping)
	}

	// 2. Query must enforce SET SESSION TRANSACTION READ ONLY + START TRANSACTION READ ONLY,
	//    preserve real NULL (nil), and honor maxRows truncation.
	qr, err := eng.Query(ctx, "SELECT id, note FROM items", 2)
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	if !qr.ReadOnlyEnforced || !qr.Truncated || qr.RowCount != 2 {
		t.Fatalf("unexpected QueryResult meta: %+v", qr)
	}
	if qr.Rows[0][1] != "alpha" || qr.Rows[1][1] != nil {
		t.Fatalf("expected row[1][1] to preserve real nil NULL, got %#v", qr.Rows)
	}

	// 3. LedgerState (SQL-08) must check information_schema without issuing any DDL.
	exists, applied, err := eng.LedgerState(ctx)
	if err != nil {
		t.Fatalf("LedgerState: %v", err)
	}
	if exists || len(applied) != 0 {
		t.Fatalf("expected clean DB ledger exists=false, got exists=%v applied=%v", exists, applied)
	}

	// 4. Inspect wire query log: verify read-only guard executed before user query and ZERO DDL was sent.
	wire := srv.recordedQueries()
	var sawSessionRO, sawStartRO, sawUserSelect bool
	for _, q := range wire {
		u := strings.ToUpper(q)
		if strings.Contains(u, "CREATE TABLE") {
			t.Fatalf("SQL-08 violation: read-only LedgerState/Query sent DDL on the wire: %q", q)
		}
		if strings.Contains(u, "SET SESSION TRANSACTION READ ONLY") {
			sawSessionRO = true
		}
		if strings.Contains(u, "START TRANSACTION READ ONLY") {
			sawStartRO = true
		}
		if strings.Contains(u, "SELECT ID, NOTE FROM ITEMS") {
			if !sawSessionRO || !sawStartRO {
				t.Fatalf("user query ran before read-only transaction guard! wire=%v", wire)
			}
			sawUserSelect = true
		}
	}
	if !sawUserSelect {
		t.Fatalf("expected user SELECT on wire, got %v", wire)
	}
}
