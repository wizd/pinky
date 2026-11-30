package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/DIYgod/pinky/internal/filetransfer"
)

// An opt-in contract test using the actual issuer from the adjacent repository.
func TestVCorpBrokerInterop(t *testing.T) {
	checkout := os.Getenv("VCORP_CHECKOUT")
	if checkout == "" {
		t.Skip("set VCORP_CHECKOUT to the opus-video-maker checkout")
	}
	ctx, stop := context.WithTimeout(context.Background(), time.Minute)
	defer stop()
	registry := t.TempDir()
	relay, err := filetransfer.NewManagedRelay(t.TempDir(), filepath.Join(registry, "registry.json"))
	if err != nil {
		t.Fatal(err)
	}
	relayHTTP := httptest.NewServer(relay)
	defer relayHTTP.Close()
	config, err := json.Marshal(map[string]string{"upstream": relayHTTP.URL, "dataDir": t.TempDir(), "registryDir": registry})
	if err != nil {
		t.Fatal(err)
	}
	node := exec.CommandContext(ctx, "node", "--input-type=module", "-e", `
import fs from 'node:fs';
import express from 'express';
import {openPhoneFiles} from './src/phone-files.js';
import {openPhoneFilePairing, phoneFileRelayProxy} from './src/phone-file-pairing.js';
const {upstream, dataDir, registryDir} = JSON.parse(fs.readFileSync(0, 'utf8'));
const pairing = openPhoneFilePairing({dataDir, registryDir, publicURL:'https://maker.example'});
const enrollment = pairing.issue('alice', 'mb_0123456789abcdef', 'iPhone');
const proxy = phoneFileRelayProxy(upstream);
const job = {id:'job-a', kind:'browse', owner:'alice'};
const app = express().use(proxy.path, proxy.relay);
const server = app.listen(0,'127.0.0.1', () => {
  const origin = 'http://127.0.0.1:'+server.address().port;
  const relayURL = origin+proxy.path;
  const files = openPhoneFiles({...pairing, relayURL}, { ownsPhone: () => true, allowLoopback: true });
  const first = files.openSession(job);
  const other = files.openSession({...job, id:'job-b'});
  app.post('/continue', (_req,res) => {
    files.endSession(first);
    res.json({token:files.openSession(job)});
  }).post('/revoke', (_req,res) => {
    files.revokeDevices('alice');
    res.json({ok:true});
  }).use(files.router);
  console.log(JSON.stringify({origin, first, other, phone:{...enrollment, url:relayURL}}));
});
`)
	node.Dir, node.Stdin, node.Stderr = checkout, bytes.NewReader(config), os.Stderr
	stdout, err := node.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := node.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { stop(); _ = node.Wait() }()
	line, err := bufio.NewReader(stdout).ReadBytes('\n')
	if err != nil {
		t.Fatal(err)
	}
	var local struct {
		Origin, First, Other string
		Phone                filetransfer.Enrollment
	}
	if err := json.Unmarshal(line, &local); err != nil {
		t.Fatal(err)
	}
	p, err := filetransfer.NewClient(local.Phone)
	if err != nil {
		t.Fatal(err)
	}
	post := func(path, token string, out any) error {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, local.Origin+path, strings.NewReader(`{"device":"mb_0123456789abcdef"}`))
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			return err
		}
		defer res.Body.Close()
		if res.StatusCode != 200 {
			return fmt.Errorf("broker returned %s", res.Status)
		}
		return json.NewDecoder(res.Body).Decode(out)
	}
	agent := func(token string) *filetransfer.Client {
		t.Helper()
		var e filetransfer.Enrollment
		if err := post("/grant", token, &e); err != nil {
			t.Fatal(err)
		}
		c, err := filetransfer.NewClient(e)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	a, other := agent(local.First), agent(local.Other)
	dir := t.TempDir()
	binary := filepath.Join(dir, "pinky-files.exe")
	if log, err := exec.CommandContext(ctx, "go", "build", "-o", binary, ".").CombinedOutput(); err != nil {
		t.Fatalf("build sandbox client: %v\n%s", err, log)
	}
	if err := os.Mkdir(filepath.Join(dir, "work"), 0o700); err != nil {
		t.Fatal(err)
	}
	sandbox := func(token string, args ...string) []byte {
		t.Helper()
		script := filepath.Join(checkout, "skills", "user-browser", "scripts", "phone-files.mjs")
		cmd := exec.CommandContext(ctx, "node", append([]string{script}, args...)...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "PINKY_FILES_BIN="+binary, "OVM_PHONE_FILES_URL="+local.Origin, "OVM_PHONE_FILES_TOKEN="+token)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("sandbox command failed: %v\n%s", err, out)
		}
		return out
	}
	original := filepath.Join(dir, "original.mp4")
	if err := os.WriteFile(original, []byte("cross-repo original file"), 0o600); err != nil {
		t.Fatal(err)
	}
	var sent filetransfer.Item
	if err := json.Unmarshal(sandbox(local.First, "send", "mb_0123456789abcdef", "original.mp4"), &sent); err != nil {
		t.Fatal(err)
	}
	if _, err := other.Get(ctx, sent.ID); err == nil {
		t.Fatal("another job obtained the transfer")
	}
	staged := filepath.Join(dir, "phone")
	if _, err := p.Download(ctx, sent.ID, staged); err != nil {
		t.Fatal(err)
	}
	receipt := filetransfer.Delivery{Name: "original.mp4", Location: "ios-photos"}
	if _, err := p.Acknowledge(ctx, sent.ID, receipt); err != nil {
		t.Fatal(err)
	}
	var delivered filetransfer.Item
	if err := json.Unmarshal(sandbox(local.First, "status", "mb_0123456789abcdef", sent.ID), &delivered); err != nil {
		t.Fatal(err)
	}
	if delivered.State != "delivered" || delivered.Delivery == nil || *delivered.Delivery != receipt {
		t.Fatalf("sandbox did not receive the Photos delivery receipt: %+v", delivered)
	}
	want, err := a.Create(ctx, filetransfer.Phone)
	if err != nil {
		t.Fatal(err)
	}
	var renewal struct{ Token string }
	if err := post("/continue", "", &renewal); err != nil {
		t.Fatal(err)
	}
	if err := post("/grant", local.First, new(filetransfer.Enrollment)); err == nil {
		t.Fatal("closed sandbox session received another grant")
	}
	if _, err := p.Upload(ctx, want.ID, staged, "returned.zip"); err != nil {
		t.Fatal(err)
	}
	sandbox(renewal.Token, "receive", "mb_0123456789abcdef", want.ID, "received.zip")
	destination := filepath.Join(dir, "work", "phone-files", "received.zip")
	if got, err := os.ReadFile(destination); err != nil || string(got) != "cross-repo original file" {
		t.Fatalf("original bytes changed: %q, %v", got, err)
	}
	if err := post("/revoke", "", new(struct{})); err != nil {
		t.Fatal(err)
	}
	if _, err := p.List(ctx); err == nil {
		t.Fatal("revoked phone can still access the relay")
	}
	if _, err := a.List(ctx); err == nil {
		t.Fatal("issued grant can still access the revoked pair")
	}
}
