package main

import (
	"archive/tar"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"filippo.io/age"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/davidallada/open-s3-for-q/internal/admin"
	"github.com/davidallada/open-s3-for-q/internal/backup"
	"github.com/davidallada/open-s3-for-q/internal/platform"
	"github.com/davidallada/open-s3-for-q/internal/registry"
)

// backupPassword is the backups' password: distinctive, so a test can look for it in any answer.
const backupPassword = "Zq7-backup-pw-distinctive"

// backupSite is a consoleSite with the folder s3-backups in the share Docs, and returns that
// folder. Backups are encrypted with a cheap scrypt: the default takes seconds under -race.
func backupSite(t *testing.T) (*site, string) {
	t.Helper()
	setForTest(t, &backup.WorkFactor, 10)
	s, root := consoleSite(t)
	folder := filepath.Join(root, "Docs", "s3-backups")
	if err := os.Mkdir(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	return s, folder
}

// backupOn turns the backup on, to folder. The folder need not exist to be shown in the console.
func backupOn(t *testing.T, s *site, folder string) {
	t.Helper()
	if err := s.reg.SetBackup(registry.Backup{Folder: folder, Password: backupPassword, Keep: 30}); err != nil {
		t.Fatal(err)
	}
}

// setUp is the Set up backup form for the folder s3-backups of Docs.
func setUp() url.Values {
	return url.Values{"set": {"1"}, "password": {backupPassword}, "confirm": {backupPassword}, "folder": {"Docs/s3-backups"}, "keep": {"30"}}
}

// waitForBackups waits until folder holds n backups, and returns their names.
func waitForBackups(t *testing.T, folder string, n int) []string {
	t.Helper()
	var found []string
	eventually(t, fmt.Sprintf("%d backups in %s", n, folder), func() error {
		var err error
		if found, err = filepath.Glob(filepath.Join(folder, "open-s3-for-q-state-*.tar.age")); err == nil && len(found) < n {
			err = fmt.Errorf("found %q", found)
		}
		return err
	})
	return found
}

// restore does what docs/backup-and-restore.md says: age -d, then tar -x -p into an empty folder.
func restore(t *testing.T, file, dir string) {
	t.Helper()
	f, err := os.Open(file)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	id, err := age.NewScryptIdentity(backupPassword)
	if err != nil {
		t.Fatal(err)
	}
	plain, err := age.Decrypt(f, id)
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(plain)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return
		}
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, hdr.Name)
		if hdr.Typeflag == tar.TypeDir {
			if err := os.MkdirAll(path, hdr.FileInfo().Mode().Perm()); err != nil {
				t.Fatal(err)
			}
			continue
		}
		data, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, hdr.FileInfo().Mode().Perm()); err != nil {
			t.Fatal(err)
		}
	}
}

// The backup set up in the console brings a lost state back: a new server on the restored state
// directory serves the same bucket to the same key.
func TestBackupRestoresTheState(t *testing.T) {
	s, folder := backupSite(t)
	s.addBucket("bucket1", "alice")
	key := s.addUser(localUser("alice"))
	gw := s.start()
	if err := put(t, gw.client(key.AccessKey, key.SecretKey), "bucket1", "object"); err != nil {
		t.Fatal(err)
	}
	gw.adminClient(t).done("/backup", setUp())
	backups := waitForBackups(t, folder, 1)
	gw.stop()

	restored := t.TempDir()
	restore(t, backups[0], restored)
	client := startGateway(t, restored, s.nas).client(key.AccessKey, key.SecretKey)
	if _, err := client.HeadObject(t.Context(), &s3.HeadObjectInput{Bucket: aws.String("bucket1"), Key: aws.String("object")}); err != nil {
		t.Errorf("HeadObject with the key, on the restored state: %v", err)
	}
}

// A backup set up before the start is written at the start, and the metric says when.
func TestBackupIsWrittenAtStart(t *testing.T) {
	s, folder := backupSite(t)
	backupOn(t, s, folder)
	gw := startGateway(t, s.stateDir, s.nas, "-metrics-listen", freePort)
	waitForBackups(t, folder, 1)
	// The file is there before Write returns, and the metric is set after.
	waitForBackupMetric(t, gw)
}

// waitForBackupMetric waits until gw's /metrics has the time of the last backup.
func waitForBackupMetric(t *testing.T, gw running) {
	t.Helper()
	written := regexp.MustCompile(`(?m)^os3q_backup_last_success_timestamp_seconds [1-9]`)
	eventually(t, "the time of the last backup in /metrics", func() error {
		if _, scrape := httpGet(t, gw.listen["-metrics-listen"], "/metrics"); !written.MatchString(scrape) {
			return fmt.Errorf("not in:\n%s", scrape)
		}
		return nil
	})
}

// A backup written whose prune then failed is still written: the metric says when, and the pages
// say so with the prune's error, and not that it failed.
func TestBackupWrittenButNotPrunedSetsTheMetric(t *testing.T) {
	setForTest(t, &writeBackup, func(stateDir string, b registry.Backup) (string, error) {
		file, err := backup.Write(stateDir, b)
		if err != nil {
			t.Error(err)
		}
		return file, errors.New("prune: remove refused")
	})
	s, folder := backupSite(t)
	// Without a space, Overview shows the first steps and not what needs a look.
	if err := s.reg.AddSpace(registry.Space{Name: "docs", Path: filepath.Dir(folder)}); err != nil {
		t.Fatal(err)
	}
	backupOn(t, s, folder)
	gw := startGateway(t, s.stateDir, s.nas, "-metrics-listen", freePort)
	waitForBackupMetric(t, gw)
	browser := gw.adminClient(t)
	eventually(t, "the backup shown written, with the prune's error", func() error {
		page := browser.page("/backup")
		if !strings.Contains(page, `<span class="badge warn">Written, clean-up failed</span>`) ||
			!strings.Contains(page, "The last backup was written, but prune: remove refused") {
			return errors.New("the page does not show it")
		}
		return nil
	})
	page := browser.page("/", "The last backup was written, but the clean-up after it failed.")
	if strings.Contains(page, "All good") || strings.Contains(page, "The last backup failed") {
		t.Error("Overview says that all is good, or that the backup failed")
	}
}

// With no change at all, a backup is written again on the timer.
func TestBackupIsWrittenOnTheTimer(t *testing.T) {
	setForTest(t, &backupEvery, 50*time.Millisecond)
	s, folder := backupSite(t)
	backupOn(t, s, folder)
	s.start()
	waitForBackups(t, folder, 2) // names are to the second, so this takes one
}

// A backup that wrote nothing, as to a share not mounted yet at boot, is tried again with the closed buckets.
func TestFailedBackupIsTriedAgain(t *testing.T) {
	setForTest(t, &reopenEvery, 50*time.Millisecond)
	s, folder := backupSite(t)
	// Without a space, Overview shows the first steps and not what needs a look.
	if err := s.reg.AddSpace(registry.Space{Name: "docs", Path: filepath.Dir(folder)}); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(folder); err != nil {
		t.Fatal(err)
	}
	backupOn(t, s, folder)
	browser := s.start().adminClient(t)
	eventually(t, "the backup at start shown failed", func() error {
		if !strings.Contains(browser.page("/backup"), `<span class="badge bad">Failed</span>`) {
			return errors.New("the page does not show it")
		}
		return nil
	})
	if page := browser.page("/", "The last backup failed."); strings.Contains(page, "All good") {
		t.Error("Overview says that all is good while the last backup failed")
	}
	if err := os.Mkdir(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	waitForBackups(t, folder, 1)
	eventually(t, "Overview shown all good again", func() error {
		if !strings.Contains(browser.page("/"), "All good") {
			return errors.New("the page does not show it")
		}
		return nil
	})
}

func TestConsoleBackupOff(t *testing.T) {
	s, _ := backupSite(t)
	s.start().adminClient(t).page("/backup", "Backup is off", `href="`+admin.Path+`/backup?set=1">Set up backup</a>`)
}

// The restore steps extract into the State folder the Backup page shows, on or off.
func TestConsoleBackupShowsTheStateFolder(t *testing.T) {
	s, _ := backupSite(t)
	browser := s.start().adminClient(t)
	shown := "<dt>State folder</dt><dd class=\"mono\">" + s.stateDir + "</dd>"
	browser.page("/backup", shown)
	browser.done("/backup", setUp())
	browser.page("/backup", shown)
}

func TestConsoleSetUpBackup(t *testing.T) {
	s, folder := backupSite(t)
	browser := s.start().adminClient(t)

	page := browser.done("/backup", setUp())
	for _, want := range []string{"Backup set up.", folder, "The newest 30 backups, and the last one of each of the newest 30 days with a backup", "Change backup"} {
		if !strings.Contains(page, want) {
			t.Errorf("the page after Set up backup does not show %q", want)
		}
	}
	if got := s.saved().Backup; got == nil || *got != (registry.Backup{Folder: folder, Password: backupPassword, Keep: 30}) {
		t.Errorf("Backup = %+v", got)
	}
}

// A bucket made later on the backup folder would serve the backups over S3.
func TestConsoleCreateBucketOnTheBackupFolderRefused(t *testing.T) {
	s, folder := backupSite(t)
	if err := s.reg.AddSpace(registry.Space{Name: "docs", Path: filepath.Dir(folder), Users: []string{"alice"}}); err != nil {
		t.Fatal(err)
	}
	backupOn(t, s, folder)
	browser := s.start().adminClient(t)

	status, body, _ := browser.submit("/buckets", url.Values{"new": {"1"}, "name": {"backups"}, "space": {"docs"}, "folder": {"s3-backups"}})
	if status != http.StatusBadRequest || !strings.Contains(body, "overlaps the backup folder") {
		t.Errorf("Create bucket on the backup folder = %d, want 400 and the overlap:\n%s", status, body)
	}
}

// Activity says what was set up, without the password.
func TestConsoleSetUpBackupIsRecorded(t *testing.T) {
	s, folder := backupSite(t)
	browser := s.start().adminClient(t)
	browser.done("/backup", setUp())
	browser.page("/activity", "Backup set up: into "+folder+", keeping the newest 30 backups, and the last one of each of the newest 30 days with a backup.")
}

// The password is in no answer: not the API's state, a page, a panel, a refused form or Activity.
func TestBackupPasswordIsShownNowhere(t *testing.T) {
	s, _ := backupSite(t)
	browser := s.start().adminClient(t)
	browser.done("/backup", setUp())
	changed := setUp()
	changed.Set("password", backupPassword+"-new")
	changed.Set("confirm", backupPassword+"-new")
	browser.done("/backup", changed)

	answers := map[string]string{}
	for _, path := range []string{"/api/v1/state", "/backup", "/backup?set=1", "/backup?set=1&off=1&still=1", "/activity", "/"} {
		answers["GET "+path] = browser.page(path)
	}
	refused := setUp()
	refused.Set("keep", "0")
	status, body, _ := browser.submit("/backup", refused)
	if status != http.StatusBadRequest {
		t.Errorf("POST /backup that keeps no backup = %d, want 400", status)
	}
	answers["refused POST /backup"] = body
	for name, body := range answers {
		if strings.Contains(body, backupPassword) {
			t.Errorf("%s shows the password:\n%s", name, body)
		}
	}
}

// The backup is written after a change, and the page then shows it.
func TestConsoleBackupShowsTheLastBackup(t *testing.T) {
	s, folder := backupSite(t)
	browser := s.start().adminClient(t)
	browser.done("/backup", setUp())
	// The file is there before Write returns, and the page shows the result after.
	eventually(t, "the backup shown written", func() error {
		if !strings.Contains(browser.page("/backup"), `<span class="badge ok">Written</span>`) {
			return errors.New("the page does not show it")
		}
		return nil
	})
	browser.page("/backup", filepath.Base(waitForBackups(t, folder, 1)[0]))
}

// After a change of folder the page still says where the last backup is, until the first one into the
// new folder is written.
func TestConsoleBackupShowsWhereTheLastBackupIsAfterAChangeOfFolder(t *testing.T) {
	written := make(chan struct{})
	backups := 0
	setForTest(t, &writeBackup, func(stateDir string, b registry.Backup) (string, error) {
		if backups++; backups > 1 {
			<-written // the backup after the change takes until the page was looked at
		}
		return backup.Write(stateDir, b)
	})
	s, folder := backupSite(t)
	backupOn(t, s, folder)
	browser := s.start().adminClient(t)
	defer close(written) // before the server's stop, which waits for the backup
	file := waitForBackups(t, folder, 1)[0]
	eventually(t, "the first backup shown", func() error {
		if !strings.Contains(browser.page("/backup"), filepath.Base(file)) {
			return errors.New("the page does not show it")
		}
		return nil
	})

	page := browser.done("/backup", url.Values{"set": {"1"}, "folder": {"Media"}, "keep": {"30"}})
	now := s.saved().Backup.Folder
	if now == folder || !strings.Contains(page, `<dt>Folder</dt><dd class="mono">`+now+`</dd>`) || !strings.Contains(page, `<dt>File</dt><dd class="mono">`+file+`</dd>`) {
		t.Errorf("after the change of folder to %s the page does not show it, with the last backup at %s:\n%s", now, file, page)
	}
}

// Change backup opens with the backup as it is, and an empty password keeps the saved one.
func TestConsoleChangeBackupKeepsThePassword(t *testing.T) {
	s, folder := backupSite(t)
	browser := s.start().adminClient(t)
	browser.done("/backup", setUp())

	browser.page("/backup?set=1", panelTitle("Change backup"), `<option value="Docs/s3-backups" selected>Docs/s3-backups</option>`, `value="30"`, "Left empty, the password stays as it is.", `<button class="btn pri">`, "Save backup</button>")
	change := url.Values{"set": {"1"}, "folder": {"Docs/s3-backups"}, "keep": {"7"}}
	if page := browser.done("/backup", change); !strings.Contains(page, "Backup saved.") {
		t.Errorf("the page after Save backup does not say so:\n%s", page)
	}
	if got := s.saved().Backup; got == nil || *got != (registry.Backup{Folder: folder, Password: backupPassword, Keep: 7}) {
		t.Errorf("Backup = %+v, want 7 kept and the password as it was", got)
	}
	browser.page("/activity", "Backup changed: into "+folder+", keeping the newest 7 backups, and the last one of each of the newest 7 days with a backup.")
}

// A new password on Change backup is saved, and Activity says it changed.
func TestConsoleChangeBackupPassword(t *testing.T) {
	s, folder := backupSite(t)
	browser := s.start().adminClient(t)
	browser.done("/backup", setUp())

	change := setUp()
	change.Set("password", "another long password")
	change.Set("confirm", "another long password")
	browser.done("/backup", change)
	if got := s.saved().Backup; got == nil || got.Password != "another long password" {
		t.Error("the new password is not saved")
	}
	browser.page("/activity", "Backup changed: into "+folder+", keeping the newest 30 backups, and the last one of each of the newest 30 days with a backup; password changed.")
}

// Turn off backup is a confirm over the Change backup panel; Keep backup leads back to the panel.
func TestConsoleTurnOffBackup(t *testing.T) {
	s, folder := backupSite(t)
	browser := s.start().adminClient(t)
	browser.done("/backup", setUp())

	browser.page("/backup?set=1&off=1&still=1", "Turn off the backup?", folder, keepLeadsBackTo("backup?set=1", "Keep backup"), `<button class="btn del">Turn off backup</button>`)
	browser.page("/backup?set=1", `href="`+admin.Path+`/backup?set=1&amp;off=1&amp;still=1">Turn off backup</a>`)
	page := browser.done("/backup/off", url.Values{"off": {"1"}, "set": {"1"}})
	if !strings.Contains(page, "Backup turned off.") || !strings.Contains(page, "Backup is off") {
		t.Errorf("the page after Turn off backup does not say so:\n%s", page)
	}
	if got := s.saved().Backup; got != nil {
		t.Errorf("Backup = %+v after Turn off backup, want nil", got)
	}
}

// fieldBefore names the field just before the page's first form error: the one it is shown under.
func fieldBefore(body string) string {
	before, _, _ := strings.Cut(body, `<p class="ferr" role="alert">`)
	field, at := "", -1
	for _, id := range []string{"password", "confirm", "folder", "keep"} {
		if i := strings.LastIndex(before, `id="`+id+`"`); i > at {
			field, at = id, i
		}
	}
	return field
}

// A refused backup says why once, under the field it is about, and saves nothing.
func TestConsoleSetUpBackupRefused(t *testing.T) {
	s, _ := backupSite(t)
	bucketFolder := s.addBucket("bucket1")
	s.nas.ShareList = append(s.nas.ShareList,
		platform.Share{Name: "State", Path: s.stateDir},
		platform.Share{Name: "Bucket", Path: filepath.Dir(bucketFolder)})
	browser := s.start().adminClient(t)

	for _, tc := range []struct {
		why, field string
		edit       url.Values
		want       string
	}{
		{"no password", "password", url.Values{"password": {""}, "confirm": {""}}, "A backup password is at least 12 characters."},
		{"a short password", "password", url.Values{"password": {"short"}, "confirm": {"short"}}, "A backup password is at least 12 characters."},
		{"passwords that differ", "confirm", url.Values{"confirm": {"something else"}}, "The two passwords differ."},
		{"no folder", "folder", url.Values{"folder": {""}}, "Pick a folder."},
		{"a folder not there", "folder", url.Values{"folder": {"Docs/nope"}}, "does not exist."},
		{"the state's folder", "folder", url.Values{"folder": {"State"}}, "own state, which holds every secret key."},
		{"a bucket's folder", "folder", url.Values{"folder": {"Bucket/folder"}}, "is in the folder of the bucket bucket1, so the backups would be served over S3."},
		{"keep 0", "keep", url.Values{"keep": {"0"}}, "Keep 1 to 365 backups."},
		{"keep not a number", "keep", url.Values{"keep": {"many"}}, "Keep 1 to 365 backups."},
	} {
		fields := setUp()
		for k, v := range tc.edit {
			fields[k] = v
		}
		status, body, _ := browser.submit("/backup", fields)
		if status != http.StatusBadRequest || strings.Count(body, `role="alert"`) != 1 || !strings.Contains(body, tc.want) || fieldBefore(body) != tc.field {
			t.Errorf("%s = %d, want 400 and %q once, under %s (it is under %q):\n%s", tc.why, status, tc.want, tc.field, fieldBefore(body), body)
		}
	}
	if got := s.saved().Backup; got != nil {
		t.Errorf("refused forms saved %+v", got)
	}
}

// The folder list offers only folders the backup may go to: not a bucket's.
func TestConsoleBackupFoldersLeaveOutBuckets(t *testing.T) {
	s, _ := backupSite(t)
	bucketFolder := s.addBucket("bucket1")
	if err := os.Mkdir(filepath.Join(filepath.Dir(bucketFolder), "free"), 0o755); err != nil {
		t.Fatal(err)
	}
	s.nas.ShareList = append(s.nas.ShareList, platform.Share{Name: "Bucket", Path: filepath.Dir(bucketFolder)})
	page := s.start().adminClient(t).page("/backup?set=1", "<option value=\"Bucket/free\">Bucket/free</option>", "<option value=\"Bucket\">Bucket</option>", "<option value=\"Docs/s3-backups\">Docs/s3-backups</option>")
	if strings.Contains(page, "<option value=\"Bucket/folder\">Bucket/folder</option>") {
		t.Error("the folder list offers the bucket's folder")
	}
}
