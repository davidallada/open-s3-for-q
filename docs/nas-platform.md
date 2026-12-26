# The NAS platform: QuTS hero firmware and ZFS

What we know about the QuTS hero platform that the design depends on. Sources: inspection over SSH
as an administrator account, and live clone tests as a non-root user with Python in a scratch
directory on a ZFS dataset, on a QuTS hero h6.0.2 NAS; what says h6.0.3 was observed on 2026-12-25,
after its update. Labels: **observed** = command output on
the NAS; **tested** = a live test that created files; **inferred** = reasoning, with what would
confirm it.

## Firmware

- QuTS hero **h6.0.2.3656**, build 20261023 (`/etc/default_config/uLinux.conf`), kernel
  `6.6.32-qnap`, x86_64 (observed).
- Since then: QuTS hero **h6.0.3.3696**, build 20261202, kernel `6.6.32-qnap`
  (`/etc/default_config/uLinux.conf`) (observed, 2026-12-25).
- `getcfg System Version` prints `5.6.0` (observed, on both). The two numbers are **inferred** to
  be the hero release and an internal base version. Use the hero release (h6.0.3 now) when a QuTS
  hero document asks for the firmware version.

## ZFS

- QuTS hero has its own ZFS. No version string exists anywhere: `zfs version`, `modinfo` and
  `/sys/module/zfs/version` are all absent (observed).
- The upstream feature flags `hole_birth`, `large_blocks`, `zstd` and `block_cloning` are absent
  (observed).
- Modules: `zfs`, `icp`, `lpl`. Feature-flag pools, 25 flags each, many not in upstream ZFS. There
  is no `zpool upgrade` subcommand (observed).
- `zfs userspace` and `zfs groupspace` exist. There is no `zfs projectspace` subcommand and no
  `project*` property (observed on h6.0.3, 2026-12-25). So ZFS accounting cannot give the size of
  one folder, and a bucket is a folder.
- Two datasets inspected, one on an SSD pool and one on an HDD pool: `recordsize=128K`, `compression=on`, `dedup=off`, `xattr=on`,
  `acltype=richacl`, `atime=rel`, and the vendor property `fastcopy=on` (observed). No `dnodesize`
  property exists.
- Every shared folder is a ZFS dataset of its own with its own filesystem ID. `df -k /share/<share>`
  and `statvfs` on it report that dataset alone: (blocks - bfree) × block size is the data in the
  share, and bavail × block size is what it can still take: the pool's free space, or less under a
  quota. Shares on one pool report the same free space (tested).

## File cloning (what multipart assembly needs)

The upstream `block_cloning` feature flag is absent, but QuTS hero's ZFS has its own clone
implementation, and it works for a normal user.

| Question | Answer | Label |
|---|---|---|
| Clone a whole file without copying | Yes. `FICLONE` of 256 MiB took 0.044 s, checksums matched. | tested |
| Clone a byte range into an offset of another file | Yes. `FICLONERANGE` of the first 64 MiB of one file into offset 64 MiB of a new file worked; the gap before it reads as zeros. | tested |
| Does `copy_file_range` clone | Yes. 256 MiB in 0.013 s, and the dataset's shared-bytes counter rose by exactly 256 MiB. A plain read-and-write copy did not move it. | tested |
| Does it need root | No. All of the above ran as a non-root user. | tested |
| Alignment | **Source and destination offsets must be multiples of the record size (128K).** Offsets of 4K to 64K fail with errno 6 (`ENXIO`); 128K and 256K work. Lengths and file tails may be unaligned. | tested |
| Copy-on-write | Holds. Overwriting 1 MiB of a clone left the source unchanged, and shared bytes dropped by exactly 1 MiB. | tested |
| An S3-style join | Parts of 32 MiB, 32 MiB and 10 MiB + 12345 bytes cloned to offsets 0, 32 MiB and 64 MiB in 0.003 s, checksum matched. | tested |
| Across pools or datasets | Unknown. | not tested |
| `cp --reflink` | Not available: the NAS has coreutils 6.7. | observed |

**What this means for us.**

- versitygw joins parts with `copy_file_range` and stages them inside the bucket's own directory, so
  parts and target are on one dataset. Completing a multipart upload therefore clones, with no
  code from us. Tested through versitygw: 6 GiB in 192 parts completed in 1.7 s and the
  shared-bytes counter rose by 6 GiB.
- A part clones only when its offset in the final object is a multiple of 128K, which holds as long
  as every earlier part's size is. Common part sizes (5, 8, 16 and 32 MiB) all are. After one
  odd-sized part that is not the last, the remaining parts are copied.
- When the clone is refused, the join falls back to an ordinary copy (tested): an upload with a
  5,255,225-byte second part completed correctly in 1.2 s per GiB, with only the first part cloned.
- Space accounting: the dataset's `used`, `referenced` and `logicalused`, and `du`, all count a
  clone at full size. Only the vendor property `thin_shared_byte` and the pool's `allocated` show
  the sharing (tested). This is harmless for objects, because staged parts are deleted after the
  join, but per-space usage figures read while uploads are in flight will overstate.

## Unnamed temp files do not work

On this ZFS a file opened with `O_TMPFILE` cannot take an xattr (errno 61) and cannot be linked to
a name (errno 18), although the open itself succeeds (tested). Named files behave normally: xattrs
up to 60,000 bytes, kept across rename. Open S3 for Q sets `ForceNoTmpFile` so uploads skip the
`O_TMPFILE` path directly.

## A flush after each delete costs little

versitygw since `b7199249` (2026-12-24, not in our pin `6f58b3727b49`) flushes the parent folder after
every delete when `Fsync` is set, as it is here. On a workstation's ext4 disk that took a
`DeleteObjects` of 1,000 keys from under 0.5 s to seconds. Not here (tested, 2026-12-25): our server
built with each version, not as root, 1 KiB objects over loopback, median of 5 runs with the slowest
in brackets, while the NAS did its other work.

| `DeleteObjects` of 1,000 keys | Pin | versitygw main `2543e026b28d` |
|---|---|---|
| SSD mirrors, all in one folder | 0.07 s (0.08) | 0.20 s (0.23) |
| SSD mirrors, each in its own folder | 0.13 s (0.15) | 0.23 s (0.33) |
| Hard disks (RAID-Z2), all in one folder | 0.04 s (1.04) | 0.13 s (0.37) |
| Hard disks (RAID-Z2), each in its own folder | 0.07 s (1.05) | 0.21 s (0.40) |

One `DeleteObject` stayed under 0.6 ms (median of 50) with both. So delete speed is no reason to hold
back a versitygw bump.

## Shared folders and user accounts

`ls -l /share`: a shared folder is a symbolic link directly in `/share` with a relative target
`<volume>_DATA/<folder>`, for example `Public -> ZFS2_DATA/Public`. Names can contain spaces.
`/share` also holds real directories that are not shares (`ZFS2_DATA`, `HDA_DATA`, `NFSv=4`), links
to hidden folders (a Time Machine target such as `TMBackup -> ZFS531_DATA/.timemachine`), and links
to cloud mounts whose target is elsewhere. The rule of `Shares` (a link to a folder of a `_DATA`
volume, its name not starting with a dot) was compared with the NAS's own list (`user_cmd -s`) on
h6.0.3 (observed, 2026-12-25): everything it finds is in that list. The list also has what the rule
leaves out: a Time Machine folder, cloud mounts, and names that have no link in `/share`.

`getent group everyone` (`/usr/bin/getent`): the group `everyone`, gid 100, lists `admin` and every
account an administrator made, in the standard group format (`everyone:x:100:admin,...`). `guest`
and `httpdusr` are not members. It can hold other accounts all the same: on h6.0.3 it has 24
members where the NAS's own user list (`user_cmd -u`) has 22, and the other two are a system account
(uid 34) and an app's own account (uid 307) (observed, 2026-12-25). Domain users are not in it
(inferred).

## Tools on the NAS

Present: `strings`, `lsattr`, `python3` 3.12 (with `os.copy_file_range`, `fcntl.FICLONE`,
`fcntl.FICLONERANGE`), busybox. Missing: `strace`, `filefrag`, `xfs_io`, `perl`, `modinfo`.
`/sbin/zfs` is mode `0750`, owner `admin` (uid 0), group `administrators`.

## Still to test

1. A clone between two datasets, in one pool or across pools. Nothing in the design needs it.
