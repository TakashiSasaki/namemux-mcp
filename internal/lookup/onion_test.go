package lookup

import (
	"bufio"
	"context"
	"crypto/sha3"
	"encoding/base32"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// An encoding fixture only. No Tor credentials or external service are needed.
func fixtureAddress(version byte, corrupt bool) string {
	var data [35]byte
	for i := range 32 {
		data[i] = byte(i)
	}
	data[34] = version
	sum := sha3.Sum256(append(append([]byte(".onion checksum"), data[:32]...), version))
	copy(data[32:34], sum[:2])
	if corrupt {
		data[32] ^= 1
	}
	return strings.ToLower(base32.StdEncoding.EncodeToString(data[:])) + ".onion"
}

func TestOnionValidation(t *testing.T) {
	valid := fixtureAddress(3, false)
	for _, name := range []string{valid, strings.ToUpper(valid) + "."} {
		if v := Validate(OnionInput{name}); !v.Valid || strings.Contains(v.Reason, name) {
			t.Errorf("rejected valid fixture: %+v", v)
		}
	}
	for _, name := range []string{"", "short.onion", "https://" + valid, valid + ":80", "www." + valid,
		fixtureAddress(2, false), fixtureAddress(3, true), "0" + valid[1:], "é" + valid[2:], strings.Repeat("a", 56) + ".com"} {
		if v := Validate(OnionInput{name}); v.Valid || v.Reason == "" {
			t.Errorf("accepted bad input: %+v", v)
		}
	}
}

func hostnameFile(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "hostname")
	if err := os.WriteFile(path, []byte(fixtureAddress(3, false)+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestServiceBoundaries(t *testing.T) {
	empty, err := NewOnionServices(nil, "")
	if err != nil {
		t.Fatal(err)
	}
	if out, err := empty.Check(t.Context(), ServiceInput{}); err != nil || out.Status != "disabled" {
		t.Fatalf("got %+v %v", out, err)
	}
	path := hostnameFile(t)
	for _, entries := range [][]string{{"own=relative"}, {"Bad=" + path}, {"own=" + path, "own=" + path}, {"own=" + filepath.Dir(path)}, {"own=/"}, {"x.example=" + path}} {
		if _, err := NewOnionServices(entries, ""); err == nil {
			t.Errorf("accepted %v", entries)
		}
	}
	for _, socket := range []string{"198.51.100.1:9050", "localhost:9050", "unix:relative", "127.0.0.1:0", "0.0.0.0:9050"} {
		if _, err := NewOnionServices(nil, socket); err == nil {
			t.Errorf("accepted %q", socket)
		}
	}
	s, err := NewOnionServices([]string{"web=" + path, "docs=" + path}, "unix:"+filepath.Join(t.TempDir(), "absent"))
	if err != nil {
		t.Fatal(err)
	}
	if out, err := s.Check(t.Context(), ServiceInput{}); err != nil || out.Status != "configured" || !slices.Equal(out.Aliases, []string{"docs", "web"}) {
		t.Fatalf("aliases = %+v %v", out, err)
	}
	for _, alias := range []string{"other", "web:80", "http://web", fixtureAddress(3, false)} {
		if _, err := s.Check(t.Context(), ServiceInput{alias}); err == nil || strings.Contains(err.Error(), alias) {
			t.Errorf("unexpected alias result: %v", err)
		}
	}
	if out, err := s.Check(t.Context(), ServiceInput{"web"}); err != nil || out.Status != "unreachable" || out.HTTPStatus != 0 {
		t.Fatalf("got %+v, %v", out, err)
	}
	if err := os.WriteFile(path, []byte("invalid.onion"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := NewOnionServices([]string{"invalid=" + path}, ""); err == nil {
		t.Fatal("accepted bad hostname file")
	}
}

// Emulate one SOCKS5 connection. Require a domain-name address on the wire
// and only HEAD / on HTTP. The reply tests that a redirect is never followed.
func fakeSOCKS(ln net.Listener, host string) error {
	c, err := ln.Accept()
	if err != nil {
		return err
	}
	defer c.Close()
	if err := c.SetDeadline(time.Now().Add(4 * time.Second)); err != nil {
		return err
	}
	var head [5]byte
	if _, err := io.ReadFull(c, head[:2]); err != nil {
		return err
	}
	methods := make([]byte, int(head[1]))
	if _, err := io.ReadFull(c, methods); err != nil {
		return err
	}
	if head[0] != 5 || !slices.Contains(methods, 0) {
		return errors.New("expected SOCKS5 greeting")
	}
	if _, err := c.Write([]byte{5, 0}); err != nil {
		return err
	}
	if _, err := io.ReadFull(c, head[:]); err != nil {
		return err
	}
	if !slices.Equal(head[:4], []byte{5, 1, 0, 3}) {
		return errors.New("expected SOCKS5 CONNECT by hostname")
	}
	dest := make([]byte, int(head[4])+2)
	if _, err := io.ReadFull(c, dest); err != nil {
		return err
	}
	if string(dest[:len(dest)-2]) != host || !slices.Equal(dest[len(dest)-2:], []byte{0, 80}) {
		return errors.New("wrong SOCKS destination")
	}
	if _, err := c.Write([]byte{5, 0, 0, 1, 127, 0, 0, 1, 0, 0}); err != nil {
		return err
	}
	req, err := http.ReadRequest(bufio.NewReader(c))
	if err != nil {
		return err
	}
	defer req.Body.Close()
	if req.Host != host || req.Method != "HEAD" || req.RequestURI != "/" || req.Header.Get("Authorization") != "" || req.Header.Get("Cookie") != "" {
		return errors.New("unexpected HTTP request")
	}
	_, err = fmt.Fprint(c, "HTTP/1.1 302 Found\r\nLocation: https://example.org/\r\nConnection: close\r\nContent-Length: 0\r\n\r\n")
	return err
}

func TestServiceCheckUsesSOCKS(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	s, err := NewOnionServices([]string{"own=" + hostnameFile(t)}, ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- fakeSOCKS(ln, fixtureAddress(3, false)) }()
	out, err := s.Check(ctx, ServiceInput{"own"})
	ln.Close()
	if serverErr := <-done; serverErr != nil {
		t.Fatal(serverErr)
	}
	if err != nil || out.Status != "http_response" || out.HTTPStatus != 302 || out.Alias != "own" || out.Observed == "" {
		t.Fatalf("got %+v, %v", out, err)
	}
	js, _ := json.Marshal(out)
	if strings.Contains(string(js), ".onion") || strings.Contains(string(js), "example.org") {
		t.Fatal("disclosed service or redirect")
	}
}
