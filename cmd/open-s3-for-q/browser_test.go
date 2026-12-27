package main

import (
	"strings"
	"testing"

	"github.com/davidallada/open-s3-for-q/internal/admin"
	"github.com/davidallada/open-s3-for-q/internal/backup"
	"github.com/davidallada/open-s3-for-q/internal/registry"
)

// What the console's script and styles do, in a real browser on the dev server's data. The pages
// themselves, and what the forms change, are tested without a browser in console_test.go.
func TestConsoleInBrowser(t *testing.T) {
	setForTest(t, &backup.WorkFactor, 10) // the gateway's stop waits for a backup under way
	chrome := startChrome(t)
	s := devSite(t)
	if err := s.reg.AddSpace(registry.Space{Name: "empty", Path: t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	gw, _ := startTLSGateway(t, s, "-metrics-listen", freePort)
	console := "http://" + gw.admin + admin.Path
	// The same console by a name. Over plain HTTP that is no secure context, so a page has no clipboard, as from a NAS.
	byName := strings.Replace(console, "127.0.0.1", "nas.test", 1)
	for _, url := range []string{console, byName} {
		session := map[string]any{"name": "NAS_SID", "value": adminSID, "url": url}
		if err := chrome.call("", "Storage.setCookies", map[string]any{"cookies": []any{session}}, nil); err != nil {
			t.Fatal(err)
		}
	}

	const search, inPager = `.search input`, `[data-pagetext]`

	t.Run("a search matches the name and the path, not states", func(t *testing.T) {
		b := chrome.tab(t)
		b.open(console + "/buckets")
		const names = `#buckets-table .name a`
		b.fill(search, "BACKUPS")
		b.shows(names, "db-backups", "cluster-backups")
		b.fill(search, "metrics/logs")
		b.shows(names, "log-chunks")
		b.shows(inPager, "1 to 1 of 1")
		b.fill(search, "served") // the state of every row
		b.shows(names)
		b.shows(inPager, "Nothing matches the search")
	})

	t.Run("a filter matches the name, not buttons and hidden states", func(t *testing.T) {
		b := chrome.tab(t)
		b.open(console + "/spaces?edit=media")
		const filter, names = `[data-filter=cands]`, `#cands .name`
		b.fill(filter, "ad") // every row has an Add button
		b.shows(names, "admin")
		b.fill(filter, "new") // and a hidden New
		b.shows(names)
	})

	t.Run("Activity's search matches the whole row", func(t *testing.T) {
		b := chrome.tab(t)
		b.open(console + "/activity")
		b.fill(search, "laptop")
		b.shows(`#activity-table td.wrap`, `Key "laptop" created for alice.`, `Key "old laptop" of alice revoked.`)
	})

	t.Run("a space without buckets is not a search without a match", func(t *testing.T) {
		b := chrome.tab(t)
		b.open(console + "/buckets?in=empty")
		b.shows(inPager, "No buckets in this space")
		b.fill(search, "traces")
		b.shows(inPager, "Nothing matches the search")
		b.fill(search, "  ")
		b.shows(inPager, "No buckets in this space")
	})

	t.Run("a table has pages of 10 rows", func(t *testing.T) {
		b := chrome.tab(t)
		b.open(console + "/users")
		const names, prev, next = `#users-table .name a`, `[data-prev]`, `[data-next]`
		const disabled = `[...document.querySelectorAll("[data-prev], [data-next]")].map(e => e.disabled)`
		first := []any{"alice", "app-svc", "backup-svc", "bob", "carol", "ci-runner", "erin", "frank", "logs-svc", "metrics-svc"}
		b.shows(names, first...)
		b.shows(inPager, "1 to 10 of 12")
		b.want(disabled, []any{true, false})
		b.click(next)
		b.shows(names, "old-ci", "tester")
		b.shows(inPager, "11 to 12 of 12")
		b.want(disabled, []any{false, true})
		b.click(prev)
		b.shows(names, first...)
		b.click(next)
		b.fill(search, "ci") // a search starts at the first page, and one page needs no buttons
		b.shows(names, "ci-runner", "old-ci")
		b.shows(prev)
	})

	t.Run("Escape clears a filter, then closes the panel", func(t *testing.T) {
		b := chrome.tab(t)
		b.open(console + "/spaces?new=1")
		const filter = `[data-filter=space-users]`
		b.click(`#space-users label:has([value=alice])`)
		b.fill(filter, "bob")
		b.shows(`#space-users label`, "bob")
		b.want(`navigation.onnavigate = () => { window.left = true }, true`, true)
		b.escape()
		b.want(`document.querySelector("[data-filter=space-users]").value`, "")
		b.want(`[...document.querySelectorAll("#space-users label")].every(e => e.checkVisibility())`, true)
		b.want(`[...document.querySelectorAll("#space-users :checked")].map(e => e.value)`, []any{"alice"})
		b.want(`window.left === undefined`, true)
		b.escape()
		b.at(console + "/spaces")
	})

	t.Run("Enter in a filter does not send the form around it", func(t *testing.T) {
		b := chrome.tab(t)
		b.open(console + "/spaces?new=1&share=Work")
		b.want(`window.sent = 0, addEventListener("submit", e => { e.preventDefault(); sent++ }), true`, true)
		b.fill(`[data-filter=shares]`, "wo")
		b.enter()
		b.want(`sent`, 0.0)
	})

	t.Run("Tab stays in an open panel", func(t *testing.T) {
		b := chrome.tab(t)
		b.open(console + "/buckets?edit=traces&still=1")
		b.want(`window.outside = [], addEventListener("focusin", e => { if (!e.target.closest(".dlg")) outside.push(e.target.innerText) }), true`, true)
		for range 20 {
			b.next()
		}
		b.want(`outside`, []any{})
	})

	t.Run("a message over an open panel can be dismissed", func(t *testing.T) {
		b := chrome.tab(t)
		b.open(console + "/users?user=alice&still=1&done=key-revoked&name=old")
		b.click(`.toast a`)
		b.shows(`.toast`)
	})

	t.Run("Escape on a confirm goes back to its panel", func(t *testing.T) {
		b := chrome.tab(t)
		b.open(console + "/buckets?edit=traces&remove=traces&still=1")
		b.escape()
		b.at(console + "/buckets?edit=traces&still=1")
	})

	t.Run("Buckets' space filter stays when a panel closes", func(t *testing.T) {
		b := chrome.tab(t)
		b.open(console + "/buckets?in=metrics")
		const names, create, closes = `#buckets-table .name a`, `.head .btn.pri`, `.dlg-f a[data-close]`
		for opens, closing := range map[string]string{names: "Close", create: "Cancel"} {
			b.click(opens)
			b.shows(closes, closing)
			b.click(closes)
			b.at(console + "/buckets?in=metrics")
			b.shows(names, "metrics-store", "log-chunks", "traces")
		}
	})

	t.Run("a panel fades out, not with reduced motion", func(t *testing.T) {
		for _, motion := range []string{"no-preference", "reduce"} {
			b := chrome.tab(t)
			b.must("Emulation.setEmulatedMedia", map[string]any{"features": []any{map[string]any{"name": "prefers-reduced-motion", "value": motion}}})
			b.open(console + "/buckets?edit=traces")
			// What the panel looks like when its page goes away.
			b.want(`onpagehide = () => { sessionStorage.end = getComputedStyle(document.querySelector(".panel")).animationName }, true`, true)
			b.click(`.dlg-f a[data-close]`)
			b.at(console + "/buckets")
			b.want(`sessionStorage.end`, map[string]any{"no-preference": "scrimout", "reduce": "scrimin"}[motion])
		}
	})

	t.Run("Overview does not scroll sideways at 360 px", func(t *testing.T) {
		b := chrome.tab(t)
		b.size(360, 728)
		b.open(console + "/")
		b.want(`document.fonts.ready.then(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)`, 0.0)
	})

	t.Run("a bucket name S3 clients cannot use is marked", func(t *testing.T) {
		b := chrome.tab(t)
		b.open(console + "/buckets?new=1")
		const hint, wrong = `#name-hint`, `[data-nameerr]`
		b.shows(wrong)
		for _, name := range []string{"Not_A_Name", "ab", "two..dots", "ends-", strings.Repeat("a", 64)} {
			b.fill("#name", name)
			b.shows(hint)
			b.want(`document.querySelector("#name").matches(".err") && document.querySelector("[data-nameerr]").checkVisibility()`, true)
			b.fill("#name", "loki.chunks-1")
			b.shows(wrong)
			b.want(`document.querySelector("#name").matches(".err")`, false)
		}
	})

	t.Run("Copy copies", func(t *testing.T) {
		b := chrome.tab(t)
		b.open(console + "/buckets?edit=traces")
		const button, address = `[data-copy=bucket-url]`, `document.querySelector("#bucket-url").textContent`
		b.click(button)
		b.shows(button, "Copied")
		b.want(`navigator.clipboard.readText().then(text => text === `+address+`)`, true)
		b.shows(button, "Copy")
	})

	t.Run("Copy copies over plain HTTP, where a page has no clipboard", func(t *testing.T) {
		b := chrome.tab(t)
		b.open(byName + "/buckets?edit=documents")
		b.want(`!navigator.clipboard`, true)
		b.click(`[data-copy=bucket-url]`)
		b.shows(`[data-copy=bucket-url]`, "Copied")
		b.open(console + "/buckets?edit=documents")
		b.want(`navigator.clipboard.readText().then(text => text === document.querySelector("#bucket-url").textContent)`, true)
	})

	t.Run("a level picks the choice it counts under", func(t *testing.T) {
		b := chrome.tab(t)
		b.open(console + "/users?key=carol")
		const reach = `document.querySelector("[name=reach]:checked").value`
		change := func(name, level string) {
			b.want(`(() => { const s = document.querySelector("[name='`+name+`']"); s.value = "`+level+`"; s.dispatchEvent(new Event("change", {bubbles: true})); return s.value })()`, level)
		}
		b.want(reach, "all")
		change("b.compat", "read")
		b.want(reach, "some")
		change("every", "read")
		b.want(reach, "all")
	})

	t.Run("a new bucket gets a new folder unless one is picked", func(t *testing.T) {
		b := chrome.tab(t)
		b.open(console + "/buckets?new=1")
		b.want(`document.querySelector("#folder").options.length > 1 && document.querySelector("#folder").value`, "/new")
	})

	t.Run("a bucket name stays marked when the space changes", func(t *testing.T) {
		b := chrome.tab(t)
		b.open(console + "/buckets?new=1&still=1&space=backups&name=Not_A_Name")
		b.want(`document.querySelector("#name").matches(".err") && document.querySelector("[data-nameerr]").checkVisibility()`, true)
	})

	t.Run("an open panel has no scroll bar beside its own", func(t *testing.T) {
		b := chrome.tab(t)
		b.size(1278, 578)
		b.open(console + "/spaces?new=1&share=Lab")
		b.want(`(() => { const s = document.querySelector(".scrim"); return s.scrollHeight - s.clientHeight })()`, 0.0)
		b.want(`innerWidth - document.documentElement.clientWidth`, 0.0)
	})

	t.Run("a row that needs attention keeps its button on the line of its text", func(t *testing.T) {
		b := chrome.tab(t)
		b.open(console + "/")
		b.want(`document.fonts.ready.then(() => [...document.querySelectorAll(".attn:has(.text):has(.btn)")].map(row => {
			const text = row.querySelector(".text").getBoundingClientRect(), button = row.querySelector(".btn").getBoundingClientRect();
			return button.left >= text.right && button.top < text.bottom;
		}))`, []any{true, true, true})
	})

	t.Run("Overview's addresses are in line in a small desktop window", func(t *testing.T) {
		b := chrome.tab(t)
		b.size(1030, 578)
		b.open(console + "/")
		b.want(`document.fonts.ready.then(() => new Set([...document.querySelectorAll(".eps .code")].map(e => e.getBoundingClientRect().top)).size)`, 1.0)
	})

	t.Run("choosing a share shows its folders and keeps it in view", func(t *testing.T) {
		b := chrome.tab(t)
		b.open(console + "/spaces?new=1")
		b.shows(`#show-folders`) // only without the script
		b.fill(`[data-filter=shares]`, "Work")
		b.click(`#shares label:has([value=Work])`)
		b.shows(`label[for=folder]`, "Folder in Work (optional)")
		b.want(`(() => {
			const list = document.querySelector("#shares").getBoundingClientRect(), row = document.querySelector("#shares label:has(:checked)").getBoundingClientRect();
			return row.top > list.top - 1 && row.bottom < list.bottom + 1;
		})()`, true)
	})

	t.Run("the settings of a key show one client at a time", func(t *testing.T) {
		b := chrome.tab(t)
		b.open(console + "/users?user=metrics-svc")
		b.click(`form[action$="/keys/show"] button`)
		const pressed, shown = `[aria-pressed=true]`, `[...document.querySelectorAll("pre")].filter(e => e.checkVisibility()).map(e => e.id)`
		b.shows(pressed, "aws")
		b.want(shown, []any{"snip-aws"})
		b.click(`[data-tab=snip-rclone]`)
		b.shows(pressed, "rclone")
		b.want(shown, []any{"snip-rclone"})
		b.click(`[data-copytab]`)
		b.want(`navigator.clipboard.readText().then(text => text === document.querySelector("#snip-rclone").textContent)`, true)
	})

	t.Run("a space's panel says what saving will do", func(t *testing.T) {
		b := chrome.tab(t)
		b.open(console + "/spaces?edit=metrics")
		const members, loses = `#members .mrow`, `[data-loses]`
		row := func(list, user string) string { return list + ` .mrow:has([value=` + user + `])` }
		b.click(row("#members", "logs-svc") + ` [data-remove]`)
		b.shows(row("#members", "logs-svc")+` :is(.badge, button)`, "Will be removed", "Undo")
		b.shows(loses, "Keys of logs-svc will stop working in this space when you save.")
		b.click(row("#members", "logs-svc") + ` [data-undo]`)
		b.shows(row("#members", "logs-svc")+` :is(.badge, button)`, "Remove")
		b.shows(loses)
		b.click(row("#cands", "bob") + ` [data-add]`)
		b.shows(row("#members", "bob")+` :is(.badge, button)`, "New", "Remove")
		b.want(`[...new FormData(document.querySelector("[data-members]")).getAll("users")]`, []any{"metrics-svc", "logs-svc", "bob"})
	})

	t.Run("the first click on Add after a search adds the user", func(t *testing.T) {
		b := chrome.tab(t)
		b.open(console + "/spaces?edit=metrics")
		b.fill(`[data-filter=cands]`, "bob")
		b.click(`.mrow:has([value=bob]) [data-add]`)
		b.shows(`#members .mrow:has([value=bob]) .badge`, "New")
	})

	t.Run("Add NAS user starts in its filter, also when the script is late", func(t *testing.T) {
		b := chrome.tab(t)
		b.must("Emulation.setScriptExecutionDisabled", map[string]any{"value": true})
		b.open(console + "/users?add=1")
		b.must("Emulation.setScriptExecutionDisabled", map[string]any{"value": false})
		// Two frames on, the browser has looked for a field to focus, and the filter was still hidden.
		b.want(`new Promise(done => requestAnimationFrame(() => requestAnimationFrame(() => done(document.activeElement.tagName))))`, "BODY")
		b.want(`document.head.append(Object.assign(document.createElement("script"), {src: document.querySelector("script").src})), true`, true)
		b.want(`document.activeElement.dataset.filter`, "accounts")
	})

	t.Run("a space can be registered without the script", func(t *testing.T) {
		b := chrome.tab(t)
		b.must("Emulation.setScriptExecutionDisabled", map[string]any{"value": true})
		b.open(console + "/buckets")
		b.shows(`.search`) // it needs the script
		b.open(console + "/spaces")
		b.shows(`.srow`)
		b.click(`.head a.pri`)
		b.at(console + "/spaces?new=1")
		b.click(`#shares label:has([value=Books])`)
		b.click(`#show-folders`)
		b.shows(`label[for=folder]`, "Folder in Books (optional)")
		b.click(`.dlg-f button`)
		b.at(console + "/spaces?done=space-registered&name=books")
		b.shows(`.toast span`, "Space books registered. Next: create a bucket in it.")
	})

	t.Run("a long bucket name wraps in every panel", func(t *testing.T) {
		b := chrome.tab(t)
		long := strings.Repeat("b", 63)
		b.open(console + "/buckets?new=1&space=scratch")
		b.fill("#name", long)
		b.click(`.dlg-f button`)
		b.at(console + "/buckets?done=bucket-created&name=" + long)
		for _, panel := range []string{"/buckets?edit=" + long + "&remove=" + long, "/spaces?edit=scratch", "/users?key=tester"} {
			b.open(console + panel)
			b.want(`document.fonts.ready.then(() => [...document.querySelectorAll(".dlg, .dlg :is(div, h2, p, dd, label)")].filter(e => e.scrollWidth > e.clientWidth).map(e => e.className))`, []any{})
		}
	})
}
