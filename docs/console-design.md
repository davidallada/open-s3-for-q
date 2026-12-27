# Console design system

The admin console (`internal/admin`) is built from the small set of components below. Use one of
them, under the names below, for every page, panel, dialog and message. A change that needs a
component or a name that is not here adds it to this doc in the same PR.

"T/" means `internal/admin/templates/`, "CSS" means `internal/admin/static/console.css` and "JS"
means `internal/admin/static/console.js`.

## Constraints every component obeys

- Pages are rendered on the server: Go templates, one stylesheet, one small script, all embedded.
  The browser keeps the stylesheet, the script and the fonts, and asks on every page whether they
  changed (an `ETag` of the content, with `no-cache`). Pages name the stylesheet and the script with
  that hash (`hash`, `internal/admin/console.go`): on Back, or when it restores a tab, a browser takes
  a kept file without asking, and a page of a new version would get the look of the old one.
- Every action is a link or a form, and works without the script. The script only adds comfort
  (copy, filter, paging, Escape, the panel's fade-out).
- The content policy is `default-src 'self'` (set in `console`, `internal/admin/console.go`). No inline
  `style` attribute and no inline script, so widths come from classes or `<meter>`, not from data.
- Dark and light themes come only from the color tokens at the top of CSS. No color literal outside them.
- The console runs in a QTS desktop window of about 1278 by 728. Design for that size first, then look
  at 1030 by 578: QTS opens the window that small when the browser's own is not large.
- The look is "Cobalt & Slate": slate surfaces in steps, cobalt for actions and links, mint for healthy,
  amber for a risk, coral for broken. Mulish for headings, Instrument Sans for text, Source Code Pro for
  addresses, keys and times, each a variable font from google/fonts in `static/fonts`, with its license
  beside it; Mulish and Instrument Sans are cut to the weights the CSS uses and Latin-1. Icons are Material
  Symbols Outlined, filled, in one hidden sprite (`sprite` and `sym`, T/icons.html, Apache-2.0 beside it). Keep the storage map.

## Containers: the rule

**A panel (a wide modal) for anything with fields or a list. A narrow confirm dialog only for a yes or
no on something that cannot be undone.** Both are centered over the page.

| Container | Holds | Examples |
|---|---|---|
| Panel (centered, wide, up to the window's height) | create, inspect, edit, one item's sub-lists, a key's secret | Add NAS user, Register space, Create bucket, Create key, a space, a bucket, a user, New key (also for Show secret), Set up backup and Change backup |
| Confirm dialog (centered, narrow) | one removal or revoke | Remove the bucket, Revoke the key, Turn off the backup |

How both work without the script:

- **Open.** A link adds a query parameter, and the server renders the container over the page:
  `?new=1`, `?add=1`, `?edit=<name>`, `?key=<user>`, `?user=<name>`, `?remove=<name>`,
  `?revoke=<key>`, `?access=<key>` (a key's Access), `?set=1` (Set up backup and Change backup), `?off=1`. No `<dialog>` element and no `:target`. A confirm opened from a panel keeps the
  panel's parameter: the danger zone links to `?edit=<name>&remove=<name>&still=1`, a user's to
  `?user=<name>&remove=<name>&still=1`, and a key row's Revoke key to `?user=<name>&revoke=<key>&still=1`.
  Create key opened from a user's panel is `?user=<name>&key=<name>&still=1`: it takes the panel's place,
  and so does a key row's Access, `?user=<name>&access=<key>&still=1`; its Cancel and close icon go back to the user's panel.
  Turn off backup, in the Change backup panel's danger zone, links to `?set=1&off=1&still=1`, and its
  Keep backup goes back to `?set=1&still=1`.
- **Close.** Cancel, Close and the panel's close icon are links to the page without the parameter.
  A confirm opened from a panel renders over that panel, and its "Keep ..." link goes back to the
  panel (`?edit=<name>&still=1`, or `?user=<name>&still=1`), not to the bare list. Its form posts the
  panel's parameter too, so a refused confirm renders over the panel again. A confirm opened without
  one (`/buckets?remove=<name>`, typed by hand: no link leads there) goes back to the list. Create key
  opened from a user's panel goes back the same way: its Cancel and close icon lead to the user's
  panel, and its form posts `user`, so a refused key keeps that way back.
  Buckets' space filter (`in`) is not the panel's: the links and forms of a bucket's panel, its confirm
  and Create bucket carry it, so the list has it again after them. Only a bucket created in another
  space ends it, so that the list shows the new bucket.
- **Where a change lands.** After Revoke key, and after saving a key's Access, on the user's panel, still, with the toast. After
  Remove user, on the list with the toast: the panel's item is gone. New key's Done always leads to
  the user's panel with the toast, where the new key is in the list, whether Create key was opened
  from the panel or from a row: New key is a panel, so the user's panel takes its place. Show secret's
  Done leads to the user's panel too, still, with no toast: nothing changed.
- **Focus.** The first field of a form in a panel has `autofocus`, so the keyboard starts in the
  container: Add NAS user's account filter, Register space's and Create bucket's name, Create key's
  label, Access's choice in effect, Set up backup's password. The browser skips a field that is still hidden when it looks, so the script focuses the
  account filter when it shows it; without the script that panel focuses nothing. An item
  panel (a space, a bucket, a user) has no `autofocus`: its first job is reading, and its first
  field is below its facts. Tab stays in the container on top: the script makes the page under it
  `inert`, except a toast, which can be dismissed over a panel.
- **Motion.** A panel fades and rises in by CSS on load (`--t-in`). `still` in the query or a refused form turns that
  off, so a reload from inside an open panel does not animate again. The one condition
  is `view.Still` (`internal/admin/console.go`), which every panel uses. A panel that takes the
  place of the one it was posted from is still too, so it reads as the same panel changing: New key
  (after Create key, and after Show secret), Create key after Add NAS user with "first key" (its redirect adds `still=1`),
  Create key opened from a user's panel, the user's panel after New key's Done, and after Revoke key.
- **The script adds** Escape, which follows the close link of the container on top: on a
  confirm over a panel it is Keep, so the confirm closes and the panel stays, without animating. In a
  search or filter field that has text, Escape clears the text instead, and the panel stays open with
  what was ticked; pressed again, in the empty field, it closes the panel. Enter in such a field does
  nothing: it does not send the form around it. The script also adds the
  fade-out (`--t-out`) before a panel's close link is followed, not with reduced motion. Nothing else
  depends on it.

A dialog never holds a form with fields. A panel never asks a yes or no.

## Components

Status: **exists** = true in the code today; **exists, to merge** = today it is two or more things
to fold into one.

| Component | Job | Use / do not use | Parts | Variants | Class, partial | Status |
|---|---|---|---|---|---|---|
| Tokens | One scale for type, space, radius and shadow | Always. No new size literal outside the scales | See Tokens | dark, light | `:root` in CSS | exists: colors, then the scales in their own `:root`; every `font-size`, padding, gap, radius and shadow literal equal to a step uses its token, but the circles |
| Page head | Title, one-sentence intro, page actions | Every page, About included | `h1`, `.sub` intro, the primary on the right, with an icon (`icon` in the dict) | with or without a primary | `.head`, `{{define "pagehead"}}` | exists (T/layout.html), used by every page but Overview. Overview's head is `pagehead`'s markup inline, with an intro: its actions are the metrics address, when metrics are on, and the region, neutral badges, not a primary, and a `pagehead` key for them would have one caller |
| Button | One look per intent | `pri`: the one primary in a container. `danger`: starts a removal, by opening a confirm or by marking a member for removal (the space panel). `del`: commits a removal, in a confirm only. `quiet`: a third action | label | default, `pri`, `quiet`, `danger`, `del`, each with `sm` | `.btn` | exists |
| Icon | A glyph beside a label, never alone as the only name of a control | Navigation, a page's primary, a panel's head (a tile before the title) and its primary, the panel close, banners that warn, the confirm's title, Overview's address cards | `{{template "sym" "<name>"}}`, `aria-hidden` | n/a | `.sym`, `{{define "sprite"}}` (T/icons.html) | exists: 18 symbols; a new one is its `<symbol>` copied from google/material-design-icons (`symbols/web/<name>/materialsymbolsoutlined/<name>_24px.svg`) |
| Icon button | A control with only an icon | Panel close, and nothing else | 28 px square, `aria-label` | n/a | `.iconbtn` | exists: the panel close only (`.dlg-h .iconbtn` keeps its offset) |
| Field | Label, control, hint, error | Every input | `.fgroup`, `.flabel`, optional mark `.fopt`, control `.field`, `.fhint`, `.ferr role=alert` | text, select, select with a no-script "Show" button | `.fgroup`, `{{define "field"}}` | classes exist; no partial: the text fields' option sets differ (Add NAS user's name has no `autofocus`; Register space's has it and a template in its placeholder; Create key's label adds `maxlength`, the `err` class and its error under it; Create bucket's name is not optional, is in the mono font (`.field.mono`), and adds `autocomplete`, `data-bucketname` and the script's error; Set up backup's password, password again and backups to keep have their own types and attributes), so a `dict` partial would carry 5 or more optional keys with one caller each |
| Form error | Says why a submit was refused | See Errors | `.ferr role="alert"` | n/a | `{{define "ferr"}}` | exists (T/layout.html) |
| Pick list | Choose one or many from a long list, with a filter | Panel pickers of 6 or more options. Fewer: plain check boxes or a select | legend, filter, count, `.opt` rows | radio, check box, two columns | `.list`, `.opt` | exists |
| Member list | Add and remove members, and show what saving will do; or, read-only, one row per item with a select | A space's users; a key's level per bucket (`accessfields`, T/users.html: each bucket's row has a select of No access, Read and write, Read only) | `.mrow` rows with Remove, Undo, Add; consequence banner | n/a | `.mlist`, `.mrow` | exists; its read-only use in the bucket panel (T/buckets.html) is to move to Key-value or a plain list |
| Data table | Lists items; the name opens the item | Every list page, in a card: its head has a title, a summary and an optional hint, and a row under it has the search (and Buckets' space filter); a panel's sub-list as `.tbl` alone (a user's keys) | card head (title, summary, hint), search row, `.tbl`, pager | n/a | `.card>.tblwrap`, `.tbl`, `{{define "cardhead"}}` (dict: title, sum, search; optional hint; Buckets' is inline, for its filter), `.srow`, `{{define "search"}}` (`.field.search`, hidden until the script shows its input), `{{define "pager"}}` | exists; Buckets and Spaces put the path under the name, Spaces its share's free under its used, and a chip of its buckets' state; Buckets has a card under the table that sums up what is not served; the user panel's key list (T/users.html) is a `.tbl` without search or pager, two lines a row (label over access key, last used over created) so it fits the 760 px panel; a third line under the access key says what the key may do where (`access`); its actions are Access (a link to the key's Access panel), Show secret (a `btn sm` in a POST form: the secret is never the answer to a GET), Turn off or Turn on (a `btn sm` in a POST form) and Revoke key |
| State badge | One word for a state, one color for its severity | States only. Never a label like "Warning" | word | `ok`, `warn`, `bad`, neutral (no modifier, on `--mute-bg`/`--mut`) | `.badge` | exists; the plain `.badge` has the neutral colors, for a space panel's "Will be removed" and "New" |
| Banner | A message inside a page or a panel | `note`: a fact. `warn`: a risk. `bad`: broken now, or a refused action with no field | optional icon, text, optional action | `note`, `warn`, `bad` | `.banner` | classes exist; not a partial: a partial cannot take markup, and most banners hold some (an icon, a `mono` span, a form, a loop over keys); the confirm banners are in `confirm`. One text-only `bad` banner is a partial, `noaddress` (T/layout.html): in place of every S3 address when the NAS's own address is not found (`endpoints`, `endpointcards`, the bucket panel, the new key's snippets) |
| Toast | The result of a change | After every POST that changes state. Its verb is the button's verb | text, Dismiss link: the same page without the toast, so an open panel stays (`view.Dismiss`) | n/a | `.toast` in T/layout.html, messages in `results` (`internal/admin/console.go`) | exists |
| Empty state | Says what goes here and the next step | An empty table, and an empty card on Overview | title without a period, one sentence, at most one primary | table, card | `.empty`, `{{define "empty"}}` | the table shape is `empty` (T/layout.html), used by Users, Spaces, Buckets, Activity, Backup when it is off, and the user panel's keys (with no primary: Create key is just above it); the card shape (T/overview.html) has one caller and stays inline |
| Panel | An item or a form, in a wide modal centered over the page | See the container rule | head: title, one-line sub, close icon. Body that scrolls. Danger zone last in the body. Footer: secondary, then primary, right-aligned | form, read-only | `.scrim.panel .dlg` (600 px; 760 px with a table, the user panel; the window's height with pick lists; the page under it does not scroll), partials `panelhead` (dict: close, title, sub; optional icon, in a `.dlg-i` tile (`{{define "dlgicon"}}`, which the inline heads of Create key and New key use too); optional mono, a path after sub; optional badge and state) and `formfoot` (dict: close, sec; optional pri and its icon `picon`) | exists 10 times (5 in T/users.html, 2 in T/spaces.html, 2 in T/buckets.html, and 1 in T/backup.html for Set up backup and Change backup); `panelhead` and `formfoot` (T/layout.html) in each but two: Create key's head is `panelhead`'s markup inline, as its sub holds `<strong>`, and New key has no close icon and no secondary, so Done is the only way out and Escape does nothing (its foot is inline: Done is a link, not a submit). Show secret answers with the same New key panel for a key made before (`view.Shown`): its own title, a `sub` in place of the warning, and its own Done. `panelhead`'s sub is optional (Create bucket has none). The wrapper stays inline |
| Confirm dialog | A yes or no on something that cannot be undone | Removals and revokes only | warning icon and title, form error (first in the body), body in a `bad` banner with its icon (what stops, what stays, can it be undone), `note` banner of side effects, Keep link, `del` button | with or without `del` (cannot be done yet) | `.dlg.narrow`, `{{define "confirm"}}` (T/layout.html; dict: v, action, field, value, optional edit and panel (its query parameter, `edit` unless given; the user panel's is `user`), title, body, note, keep, optional del) | exists: `confirm` has 5 callers (2 in T/users.html, and 1 each in T/spaces.html, T/buckets.html and T/backup.html), and they are the only narrow dialogs; its ids are `confirm-title` and `confirm-body`, so it can share a page with a panel |
| Copy field | A value with a Copy button, which also copies over plain HTTP, where a page has no `navigator.clipboard` | Endpoint, keys, bucket URL | `.mono.code` with an `id`, `.btn.sm[data-copy]` hidden until the script runs | n/a | `{{define "copy"}}` | exists (T/layout.html), used by the bucket panel, the new key (twice) and `endpoints` (T/layout.html: the HTTPS and plain-HTTP addresses under their labels, or the one address, at the NAS's own address, or `noaddress`), each in its own `.row` wrapper; `endpoints` is About's Endpoint card; Overview's addresses are Address cards, which use `copy` too |
| Address card | One S3 address with what a client needs to use it | Overview only, above its cards; on the first run with a `Standby` badge | icon tile, title, badge (`Recommended` for HTTPS, `Unencrypted` for plain HTTP, `Standby` on the first run; none for a lone address), copy field, a one-line hint with two addresses, and on an HTTPS address a link that downloads its certificate (`cert`) | one address or two | `{{define "endpointcards"}}` (T/layout.html; the view) and `{{define "epcard"}}`, `.eps`, `.ep` | exists; About keeps its list of addresses (`endpoints`) |
| Version | The running version | The foot of the navigation, and a neutral badge in About's This install | mono text | n/a | `.ver` | exists |
| Key-value | Facts about one item | Panels and About | `dl` of `dt`/`dd` | n/a | `.kv` | exists, to merge: `.kv` and `.about dl`, in a change that may move pixels: About's label and value are on one line at the two ends, and its label "Third-party notices" is wider than the 90 px label column of `.kv` |
| Row list | Rows of text with a badge and an action, in a card | Overview cards, and the card under Buckets' table | badge, text, action | n/a | `.attn` | exists, to merge: `.attn` and `.step` (the first run only; `.step.on` marks the step to do next), in a change that may move pixels: `.step` has a 14 px gap, not 12, a 280 px text basis, not 200, and a rule above each row, which draws the line under the card's intro |

The snippet tabs (`.pill`, T/users.html) have one caller and are not a system component.

Go templates have no slots. A partial that needs several values (`confirm`, `pagehead`, `field`)
takes them through the `dict` template function (`internal/admin/console.go`, next to `count`),
which pairs names with values and refuses an odd count or a name that is not a string. A panel
keeps its wrapper inline in its page and shares only `panelhead` and `formfoot`.

## Vocabulary

One name per action, kept through its whole flow. `<name>` is the item's name.

| Action | Opened by | Container title | Submit | Secondary | Toast |
|---|---|---|---|---|---|
| Add a user | "Add NAS user" | Add NAS user | Add NAS user | Cancel | `<name>` added. Create a key for it from its row. |
| Register a space | "Register space" | Register space | Register space | Cancel | Space `<name>` registered. Next: create a bucket in it. |
| Create a bucket | "Create bucket" | Create bucket | Create bucket | Cancel | Bucket `<name>` created. |
| Create a key | "Create key" | Create key for `<user>` | Create key | Cancel | Key for `<user>` created. |
| See the new secret | (after Create key) | New key for `<user>` | Done, I have saved the secret | none | Key for `<user>` created. |
| Open an item | its name, a link; "Open" where a button is needed (Overview) | `<name>` | n/a | Close | n/a |
| Change a space's users | (in the space panel) | `<name>` | Save users | Cancel | Users of `<name>` saved. |
| Remove a user | "Remove user", in its panel's danger zone | Remove the user `<name>`? | Remove user | Keep user | User `<name>` removed, and its keys revoked. |
| Remove a space | "Remove space", in its panel | Remove the space `<name>`? | Remove space | Keep space | Space `<name>` removed. |
| Remove a bucket | "Remove bucket", in its panel | Remove the bucket `<name>`? | Remove bucket | Keep bucket | Bucket `<name>` removed. |
| Change what a key may do where | "Access", on a key row of the user's panel | Access of the key `<label or access key>` | Save | Cancel | Access of the key `<name>` saved. Activity: Access of the key `<name>` of `<user>` changed from `<old>` to `<new>`. |
| Turn a key off, or on again | "Turn off" or "Turn on", on a key row of the user's panel | n/a: no confirm, it can be undone | Turn off / Turn on | n/a | Key `<name>` turned off. / Key `<name>` turned on. Activity: Key `<name>` of `<user>` turned off (or on). |
| Revoke a key | "Revoke key", in the user's panel | Revoke the key `<label or access key>`? | Revoke key | Keep key | Key `<name>` revoked. |
| Show a key's secret again | "Show secret", on a key row of the user's panel | Secret of the key `<label or access key>` | Done | none | none: nothing changed. Activity: Secret of the key `<name>` of `<user>` shown. |
| Retry not-served buckets | "Retry" | n/a | Retry | n/a | Retried: every bucket is served. / Retried: some buckets are still not served. |
| Set up the backup | "Set up backup" | Set up backup | Set up backup | Cancel | Backup set up. The first backup is being written now. Activity: Backup set up: into `<folder>`, keeping the newest `<n>` backups, and the last one of each of the newest `<n>` days with a backup. |
| Change the backup | "Change backup" | Change backup | Save backup | Cancel | Backup saved. A backup is being written now. Activity: Backup changed: into `<folder>`, keeping `<the same>`, with "; password changed" when it did. Never the password. |
| Turn off the backup | "Turn off backup", in the Change backup panel's danger zone | Turn off the backup? | Turn off backup | Keep backup | Backup turned off. The backups already written stay in their folder. Activity: Backup turned off. |

Confirm titles are "Remove the `<kind>` `<name>`?", "Revoke the key `<name>`?" or "Turn off the backup?". The buttons are
"Keep `<kind>`" and "`<Verb>` `<kind>`".

| State | Word | Badge |
|---|---|---|
| A bucket is served | Served | `ok` |
| A bucket is not served | Not served | `bad` |
| A space's buckets are all served | `<n>` served | `ok` |
| Some of a space's buckets are not served | `<n>` not served | `bad` |
| A space has no bucket | No buckets | neutral |
| A key is turned off | Off | `warn`, after the key's label on its row |
| A user's account is on the NAS | Active | `ok` |
| A user's account is not on the NAS | Not found on the NAS | `bad` (on every page) |
| A space's share is not mounted | Share is away | `bad` |
| A share is writable over NFS | Writable over NFS | `warn` |
| A member will be removed when you save | Will be removed | neutral |
| A member will be added when you save | New | neutral |
| Nothing needs a look | All good | `ok` |
| The last backup was written | Written | `ok` |
| The last backup was written, but the older ones could not be cleaned up | Written, clean-up failed | `warn` |
| The last backup failed | Failed | `bad` |
| No backup since the start | Not yet | neutral |

The Backup page names the state directory "State folder" (T/backup.html), on and off: the
restore steps in [backup-and-restore.md](backup-and-restore.md) extract into the **State folder**
the Backup page shows.

About's This install card names the license "License" (Apache-2.0) and the notices file
"Third-party notices": "In the app's install folder, `THIRD_PARTY_NOTICES`". No path: the binary
is not told its install folder; only the service script knows it (`QPKG_ROOT`).

**Create bucket's folder** starts on "A new folder, named after the bucket". Serving a folder that is
already there makes its files readable over S3, so that takes a choice.

**A key's levels.** In Create key and Access, a level counts only under its own choice. With the script,
setting a level picks that choice.

**Overview** shows, in this order: the S3 addresses, Needs attention, Storage, Recent activity.

**Password fields** (Set up backup and Change backup only): "Password" and "Password again", each
`type="password"` with `autocomplete="new-password"`, and never a `value`, not even after a refused
form. On Change backup both are marked optional, and the hint says that left empty the password
stays as it is. It does with both fields empty; with text in either, the rules of a new password
apply. The panel has no Show folders button: a GET of the form would put the password in
the URL. Its one folder select lists `<share>` (the whole share) and `<share>/<folder>`, only those
a backup may go to. On Change backup the saved folder is always in it too, and selected when the
panel opens; a refused form keeps the folder picked. One of these two that cannot be offered reads
"`<folder>` (not there now)", by its path when the NAS has no share that holds it. Saving a saved
folder that is still missing is refused under the field.

## Rules

**Errors.** A refused action always says why, in one of three places:
1. Under its field, when the error is about one field (Create key's label and "What this key may
   do"). A form with several fields says which in `view.ErrField`, set by its handler (Set up backup:
   password, password again, folder, backups to keep); with none, the error is at the top, but on
   Create key under the label.
2. Otherwise at the top of the open panel's or dialog's body, never at the bottom. With a confirm
   over a panel, the confirm shows it and the panel does not.
3. With no container open, in the page banner (`.banner.bad`, T/layout.html): the page is
   rendered before the layout, and a refusal that no `ferr` showed goes to the banner.

An error is never dropped. Errors say what went wrong and how to fix it, and do not apologize. An error
is a sentence to the owner, with a capital and a full stop, in the words of the tables above, and
names the item without a program's `verb "name":` prefix. Under a confirm its body says what to do
first, so the error says only what is wrong ("The space metrics still has buckets."). The registry's
and the API's texts are the same sentences: `invalid`/`notFound` in `internal/registry` and
`sentence`/`refuse` in `internal/admin` make them.

**Empty states.** A title that says what is missing ("No buckets yet"), one sentence on what goes
here, and the one action that fills it. If that action needs something else first, offer that
instead (the Buckets page does this when there is no space yet). A table that a search leaves empty
says "Nothing matches the search" in its foot, and one that Buckets' space filter leaves empty "No
buckets in this space".

**Page head.** Every page uses `pagehead` (Overview its markup, see Page head): an `h1` that matches the navigation, a one-sentence
intro, then on the right the primary. One primary per page. A list's search is in its table's card head.

**Search and filter.** They match an item's name (in a table its cell, so the path under it too), and
not the states, notes and buttons of its row, which many rows share. A row without a name, in
Activity, is matched whole.

**Row actions.** The name opens the item's panel. At most one other row action, never a
destructive one (Users keeps "Create key"). Remove and Revoke live only in the item
panel: Remove in its danger zone, Revoke on the key rows of the user's panel, beside Show secret.

**Confirms.** The body, in a `bad` banner, says what stops, what stays, and that it cannot be undone. A `note` banner
lists the side effects (keys revoked, buckets in the space). If the action cannot be done yet, the
body says what to do first and there is no `del` button (Remove space does this while the space has buckets).

## Tokens

Only a literal that equals a step exactly uses its token. Any other literal stays until a change
moves it onto a scale after a look in the dev server.

| Token | Value |
|---|---|
| `--fs-1` | 12px |
| `--fs-2` | 13px |
| `--fs-3` | 14px |
| `--fs-4` | 16px |
| `--fs-5` | 18px |
| `--fs-6` | 24px |
| `--sp-1` .. `--sp-6` | 4, 8, 12, 16, 20, 24 px, in `padding` and `gap`; 6, 10, 14, 18, 28, 36 and larger stay literal |
| `--r-sm` | 4px |
| `--r-md` | 6px |
| `--r-lg` | 8px |
| `--shadow-lg` | `0 24px 60px rgba(0,0,0,.35)` |
| `--shadow-md` | `0 12px 30px rgba(0,0,0,.35)` |
| `--t-state` | `.1s ease-out`: hover and press |
| `--t-in` | `.2s cubic-bezier(.2,0,0,1)`: a panel opening |
| `--t-out` | `.15s cubic-bezier(.3,0,1,1)`: a panel closing |

Circles stay literal: the status dot, a badge's dot, the radio button, the step number.

## Where to see each component

Start the dev server, with sample data on the fake platform and no login:

```sh
OS3Q_DEV_LISTEN=127.0.0.1:7099 go test -v -run '^TestDevServer$' -timeout 0 ./cmd/open-s3-for-q
```

Paths are under the URL it prints; Ctrl-C stops it. Its sample data is in
`cmd/open-s3-for-q/dev_test.go`.

| Component | Path |
|---|---|
| Page head, data table, pager | `/users` (12 users), `/activity` (14 entries) |
| Row list, state badges, Retry | `/` (bucket image-cache not served, user old-ci not found, space registry on NFS) |
| Panel, read-only, with a `bad` banner | `/buckets?edit=image-cache` |
| Panel with a member list | `/spaces?edit=metrics` |
| Panel with pick lists and a `warn` banner | `/spaces?new=1&share=Lab` |
| Form panel with a select | `/buckets?new=1` |
| Field with an error under it | `/buckets?new=1`, type `Not_A_Name` (the script shows it) |
| Panel, an item with a sub-list and a danger zone | `/users?user=metrics-svc` (one key), `/users?user=frank` (no keys), `/users?user=old-ci` (not found on the NAS; Overview's Open leads there) |
| Confirm dialog | over its panel: `/buckets?edit=traces&remove=traces&still=1`, `/users?user=carol&remove=carol&still=1`, and Revoke key on a row of `/users?user=metrics-svc`; the "remove first" variant: `/spaces?edit=metrics&remove=metrics&still=1`; without a panel: `/buckets?remove=traces` |
| Key-value, copy field | `/buckets?edit=traces`, `/about` |
| Toast | `/buckets?done=bucket-created&name=traces` |
| Form panel, and New key's secret in the same panel | `/users?key=carol`, then Create key (old-ci is not on the NAS, so its key is refused, with the reason under the label); from a user's panel: Create key on `/users?user=metrics-svc`, then Done; Show secret on a key row of `/users?user=metrics-svc` |
| Backup page, form panel with password fields, a select and a danger zone, its confirm | `/backup` (on, with the backup written at the start), `/backup?set=1`, `/backup?set=1&off=1&still=1` |
| Empty states | not in the dev server (it always has data); `TestConsoleFirstRun` in `cmd/open-s3-for-q/console_test.go` renders the first run |

## Not doing

| What | Why |
|---|---|
| A CSS framework or a build step | One embedded stylesheet is enough, and a build step would be the first one in the repo |
| `<dialog>` and `showModal` as the base | Modal behavior needs the script, and every action must work without it. A later enhancement at most |
| A general tabs component | One caller (the new key's snippets) |
| Toasts that dismiss themselves, or a stack of them | One result per page load is all the server produces |
| More validation in the browser | The server decides; the bucket name check in JS stays the only one |
| A component gallery route | `consoleTemplate` is unexported, so a gallery needs a dev hook in the production binary or a new internal test server; the URL table above costs nothing |
