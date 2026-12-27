package postgres

import (
	"bufio"
	"bytes"
	"testing"
)

func FuzzReadStartupFrame(f *testing.F) {
	f.Add([]byte{0, 0, 0, 8, 0x04, 0xd2, 0x16, 0x2f})
	f.Add([]byte{0, 0, 0, 16, 0x04, 0xd2, 0x16, 0x2e, 1, 2, 3, 4, 5, 6, 7, 8})
	f.Add([]byte{0xff, 0xff, 0xff, 0xff})
	f.Fuzz(func(_ *testing.T, data []byte) {
		_, _ = ReadStartupFrame(bufio.NewReader(bytes.NewReader(data)), 4096)
	})
}

func FuzzReadTypedFrame(f *testing.F) {
	f.Add([]byte{'Q', 0, 0, 0, 12, 'S', 'E', 'L', 'E', 'C', 'T', '1', 0})
	f.Add([]byte{'Z', 0, 0, 0, 5, 'I'})
	f.Add([]byte{'E', 0xff, 0xff, 0xff, 0xff})
	f.Fuzz(func(_ *testing.T, data []byte) {
		_, _ = ReadTypedFrame(bufio.NewReader(bytes.NewReader(data)), 4096)
	})
}

func FuzzClassifySQLDetailed(f *testing.F) {
	f.Add("BEGIN; INSERT INTO orders VALUES (1); COMMIT;")
	f.Add("WITH x AS (DELETE FROM orders RETURNING *) SELECT * FROM x;")
	f.Add("ROLLBACK TO SAVEPOINT sp1; /* nested /* comment */ */ COMMIT AND CHAIN;")
	f.Add("SELECT 'COMMIT; /* not a comment' FROM $$BEGIN; END;$$")
	f.Add("E'escaped\\' COMMIT'")
	f.Fuzz(func(_ *testing.T, sql string) {
		_ = ClassifySQLDetailed(sql)
	})
}
