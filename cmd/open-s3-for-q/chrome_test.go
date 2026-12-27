package main

import (
	"bufio"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

// chrome is a headless Chrome that a test drives with the DevTools protocol
// (https://chromedevtools.github.io/devtools-protocol/). It listens on a pipe, one JSON message and a
// NUL byte at a time, so this needs no WebSocket and no library.
type chrome struct {
	in   *os.File
	out  *os.File
	msgs *bufio.Reader // over out
	log  string        // the file with what Chrome writes to stderr
	id   int           // of the last call
}

// startChrome starts google-chrome, and skips the test when it is not installed. OS3Q_BROWSER names
// another program for it, which has to be there: CI sets it, so that the test cannot be skipped.
func startChrome(t *testing.T) *chrome {
	t.Helper()
	named := os.Getenv("OS3Q_BROWSER")
	bin, err := exec.LookPath(cmp.Or(named, "google-chrome"))
	if err != nil && named != "" {
		t.Fatalf("OS3Q_BROWSER: %v", err)
	} else if err != nil {
		t.Skipf("no browser, set OS3Q_BROWSER to a Chrome or Chromium: %v", err)
	}

	dir := t.TempDir()
	cmd := exec.Command(bin, "--headless", "--remote-debugging-pipe", "--user-data-dir="+filepath.Join(dir, "profile"),
		"--no-first-run", "--force-prefers-reduced-motion",
		// Without this the first page waits for the desktop's keyring, 25 seconds when it does not answer.
		"--password-store=basic",
		// nas.test is this machine by a name, and Chrome's own services are nowhere.
		"--host-resolver-rules=MAP nas.test 127.0.0.1, MAP * ~NOTFOUND, EXCLUDE 127.0.0.1",
		"about:blank")
	log, err := os.Create(filepath.Join(dir, "log"))
	if err != nil {
		t.Fatal(err)
	}
	defer log.Close()
	cmd.Stderr = log
	fromUs, in, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer fromUs.Close()
	out, toUs, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer toUs.Close()
	cmd.ExtraFiles = []*os.File{fromUs, toUs} // Chrome reads its descriptor 3 and writes 4
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		kill := time.AfterFunc(10*time.Second, func() { _ = cmd.Process.Kill() })
		defer kill.Stop()
		in.Close() // Chrome exits when its pipe closes
		out.Close()
		_ = cmd.Wait()
	})
	c := &chrome{in: in, out: out, msgs: bufio.NewReader(out), log: log.Name()}
	// Not in a tab's session: Chrome takes back what a session allowed when it ends, some time after its tab is closed.
	allow := map[string]any{"permission": map[string]any{"name": "clipboard-read"}, "setting": "granted"}
	if err := c.call("", "Browser.setPermission", allow, nil); err != nil {
		t.Fatal(err)
	}
	return c
}

// call runs a method of the protocol, in the tab of the session unless that is "", and puts its result in result.
func (c *chrome) call(session, method string, params map[string]any, result any) error {
	c.id++
	msg, err := json.Marshal(struct {
		ID        int            `json:"id"`
		SessionID string         `json:"sessionId,omitempty"`
		Method    string         `json:"method"`
		Params    map[string]any `json:"params,omitempty"`
	}{c.id, session, method, params})
	if err != nil {
		return err
	}
	_, _ = c.in.Write(append(msg, 0)) // it fails when the browser is gone, and then reading says so
	if err := c.out.SetReadDeadline(time.Now().Add(30 * time.Second)); err != nil {
		return err
	}
	for {
		line, err := c.msgs.ReadBytes(0)
		if err != nil {
			log, _ := os.ReadFile(c.log)
			return fmt.Errorf("%s: no answer from the browser: %w; it wrote:\n%s", method, err, log)
		}
		var answer struct {
			ID     int
			Result json.RawMessage
			Error  *struct{ Message string }
		}
		if err := json.Unmarshal(line[:len(line)-1], &answer); err != nil {
			return err
		}
		switch {
		case answer.ID != c.id: // an event
		case answer.Error != nil:
			return fmt.Errorf("%s: %s", method, answer.Error.Message)
		case result != nil:
			return json.Unmarshal(answer.Result, result)
		default:
			return nil
		}
	}
}

// tab is a tab of the browser, for one test.
type tab struct {
	t       *testing.T
	chrome  *chrome
	session string
}

// tab opens an empty tab of the size of the console's window in QTS, and closes it when the test ends.
func (c *chrome) tab(t *testing.T) tab {
	t.Helper()
	var target struct{ TargetID string }
	if err := c.call("", "Target.createTarget", map[string]any{"url": "about:blank"}, &target); err != nil {
		t.Fatal(err)
	}
	id := map[string]any{"targetId": target.TargetID}
	t.Cleanup(func() { _ = c.call("", "Target.closeTarget", id, nil) })
	var session struct{ SessionID string }
	if err := c.call("", "Target.attachToTarget", map[string]any{"targetId": target.TargetID, "flatten": true}, &session); err != nil {
		t.Fatal(err)
	}
	b := tab{t: t, chrome: c, session: session.SessionID}
	// Active whatever the browser does with its other tabs: the closing of the last one can take the focus,
	// and a page without it has no clipboard.
	b.must("Emulation.setFocusEmulationEnabled", map[string]any{"enabled": true})
	b.size(1278, 728)
	return b
}

func (b tab) must(method string, params map[string]any) {
	b.t.Helper()
	if err := b.chrome.call(b.session, method, params, nil); err != nil {
		b.t.Fatal(err)
	}
}

func (b tab) size(width, height int) {
	b.t.Helper()
	b.must("Emulation.setDeviceMetricsOverride", map[string]any{"width": width, "height": height, "deviceScaleFactor": 1, "mobile": false})
}

// eval gives the value of a JavaScript expression in the page, waiting for it when it is a promise.
func (b tab) eval(expr string) (any, error) {
	var got struct {
		Result           struct{ Value any }
		ExceptionDetails *struct{ Exception struct{ Description string } }
	}
	err := b.chrome.call(b.session, "Runtime.evaluate", map[string]any{"expression": expr, "returnByValue": true, "awaitPromise": true}, &got)
	if err == nil && got.ExceptionDetails != nil {
		err = errors.New(got.ExceptionDetails.Exception.Description)
	}
	return got.Result.Value, err
}

// until waits until the expression has a value that is ok, and returns it; a page that is still loading may need a moment.
func (b tab) until(expr string, ok func(got any) bool, want any) any {
	b.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		got, err := b.eval(expr)
		if err == nil && ok(got) {
			return got
		}
		if time.Now().After(deadline) {
			page, _ := b.eval(`location.href`)
			b.t.Fatalf("on %v: %s\n got %#v (error %v)\nwant %#v", page, expr, got, err, want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// want waits until the expression has the value.
func (b tab) want(expr string, want any) {
	b.t.Helper()
	b.until(expr, func(got any) bool { return reflect.DeepEqual(got, want) }, want)
}

// shows waits until the elements that match the selector and can be seen have these texts, in order; none: until none can.
func (b tab) shows(selector string, texts ...any) {
	b.t.Helper()
	b.want(fmt.Sprintf(`[...document.querySelectorAll(%q)].filter(e => e.checkVisibility()).map(e => e.innerText.trim())`, selector),
		append([]any{}, texts...))
}

// at waits until the page at the URL has loaded and its script has run.
func (b tab) at(url string) {
	b.t.Helper()
	b.want(`[location.href, document.readyState]`, []any{url, "complete"})
}

func (b tab) open(url string) {
	b.t.Helper()
	b.must("Page.navigate", map[string]any{"url": url})
	b.at(url)
}

// click presses the mouse on the middle of the first element that matches the selector, which must be in reach there.
func (b tab) click(selector string) {
	b.t.Helper()
	point := b.until(fmt.Sprintf(`(() => {
		const el = document.querySelector(%q);
		el.scrollIntoView({block: "nearest"});
		const r = el.getBoundingClientRect(), x = r.x + r.width / 2, y = r.y + r.height / 2;
		return el.contains(document.elementFromPoint(x, y)) ? {x, y} : null;
	})()`, selector), func(got any) bool { return got != nil }, "a point on it").(map[string]any)
	for _, typ := range []string{"mousePressed", "mouseReleased"} {
		b.must("Input.dispatchMouseEvent", map[string]any{"type": typ, "button": "left", "clickCount": 1, "x": point["x"], "y": point["y"]})
	}
}

// fill types the text in the field in place of what it holds.
func (b tab) fill(selector, text string) {
	b.t.Helper()
	b.click(selector)
	b.want(fmt.Sprintf(`document.activeElement === document.querySelector(%q) && (document.activeElement.select(), true)`, selector), true)
	b.must("Input.insertText", map[string]any{"text": text})
}

func (b tab) escape() { b.t.Helper(); b.press("Escape", 27, "") }
func (b tab) enter()  { b.t.Helper(); b.press("Enter", 13, "\r") }
func (b tab) next()   { b.t.Helper(); b.press("Tab", 9, "") }

// press presses a key, by its name, its Windows key code and the text it types.
func (b tab) press(key string, code int, text string) {
	b.t.Helper()
	b.must("Input.dispatchKeyEvent", map[string]any{"type": "keyDown", "key": key, "code": key, "windowsVirtualKeyCode": code, "text": text})
	b.must("Input.dispatchKeyEvent", map[string]any{"type": "keyUp", "key": key, "code": key, "windowsVirtualKeyCode": code})
}
