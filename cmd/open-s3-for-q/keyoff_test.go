package main

import (
	"net/url"
	"testing"
)

// A key turned off through the API is refused as an unknown key, and works again once turned on.
func TestAKeyTurnedOffIsRefusedUntilTurnedOn(t *testing.T) {
	s := newSite(t)
	s.addBucket("bucket1", "alice")
	key := s.addUser(localUser("alice"))
	gw := s.start()
	browser, client := gw.adminClient(t), gw.client(key.AccessKey, key.SecretKey)

	browser.must("PUT", "/api/v1/keys/"+key.AccessKey+"/off", map[string]bool{"off": true}, nil)
	wantCode(t, put(t, client, "bucket1", "object"), "InvalidAccessKeyId")

	browser.must("PUT", "/api/v1/keys/"+key.AccessKey+"/off", map[string]bool{"off": false}, nil)
	if err := put(t, client, "bucket1", "object"); err != nil {
		t.Errorf("PUT with the key turned on again: %v", err)
	}
}

// Turn off on a key row keeps the key, with its secret, and the row says it is off.
func TestConsoleTurnsAKeyOff(t *testing.T) {
	s, _ := consoleSite(t)
	key := s.addUser(localUser("alice"))
	browser := s.start().adminClient(t)

	browser.done("/keys/off", url.Values{"key": {key.AccessKey}, "off": {"1"}})

	browser.page("/users?user=alice", `<span class="badge warn">Off</span>`, ">Turn on</button>")
	browser.page("/activity", "Key "+key.AccessKey[:4]+"… of alice turned off.")
	if k := s.saved().Keys[0]; !k.Off || k.SecretKey != key.SecretKey {
		t.Errorf("saved key: off %v, secret kept %v; want it off with its secret", k.Off, k.SecretKey == key.SecretKey)
	}
}

// S3 refuses a key that is turned off, so the bucket panel does not count it as one that reaches the bucket.
func TestConsoleBucketPanelLeavesOutKeysTurnedOff(t *testing.T) {
	s, _ := consoleSite(t)
	s.addBucket("bucket1", "alice")
	key := s.addUser(localUser("alice"))
	s.addUser(localUser("alice"))
	browser := s.start().adminClient(t)

	browser.page("/buckets?edit=bucket1", ">2 keys reach it<")
	browser.done("/keys/off", url.Values{"key": {key.AccessKey}, "off": {"1"}})
	browser.page("/buckets?edit=bucket1", ">1 key reaches it<")
}
