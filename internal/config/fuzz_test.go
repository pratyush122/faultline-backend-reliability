package config

import "testing"

func FuzzParseAndValidate(f *testing.F) {
	f.Add([]byte("version: \"1\"\nproject:\n  name: fuzz\n"))
	f.Add([]byte("version: \"1\"\n---\nextra: doc\n"))
	f.Add([]byte("sandbox:\n  privileged: true\n"))
	f.Add([]byte(""))
	f.Fuzz(func(_ *testing.T, data []byte) {
		_, _ = ParseAndValidate(data)
	})
}
