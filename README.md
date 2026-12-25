# Kauri

Kauri is a free and open source file backup tool, written in Go. It embeds the
[Kopia](https://kopia.io) library to store encrypted, deduplicated backups.

Every backup Kauri makes is meant to stay restorable without Kauri, using only
the standard `kopia` tool and your recovery key.

## Status: beta

**Only use Kauri for data that you have another copy of.** The betas are on
the [releases page](https://github.com/J-Stuff/Kauri/releases).
[Testing the beta](docs/testing-the-beta.md) explains how to install it and try
it safely, and lists what hasn't been tested.

What works today is a background service and a command line that controls it.
They back up folders to a local folder, a file share or S3-compatible storage, on
a schedule if you like, leave out files you name, delete old backups by the rules
you set, check that backups are still intact, and restore. S3 has only been tested
with two servers, VersityGW and MinIO.

[What a backup holds](docs/what-is-backed-up.md) lists what isn't kept, such as
NTFS permissions, and which old backups are deleted.

Known limitations:

- Kauri can only log in to a file share on Windows. On Linux, mount the share and
  use its folder.
- Kauri recognizes a USB disk under another drive letter or mount point, and skips
  a job until its disk is back. On Linux the disk has to be mounted; Kauri doesn't
  mount it. Disks in a ZFS pool aren't recognized, only their folder is.
- Kauri reads files from a snapshot of the disk where it can, so that programs can
  keep using them during a backup: with the Volume Shadow Copy Service on Windows,
  and on Linux with Btrfs, ZFS, or LVM that has free space. Many Linux systems use
  ext4 without LVM, which has no snapshots. There, and on network folders, Kauri
  reads the files as they are, so one that changes at that moment may be saved
  half-changed. `kauri backup` says which of the two happened and names files that
  changed, and the next backup reads those again. Folders on other disks inside
  the one you back up are read as they are on Linux, and listed.
- On Windows, files that OneDrive, Dropbox or a similar program keeps only online
  aren't in your backups. Kauri doesn't download them: it leaves them out, and says
  how many and which. If such a file was on this computer at the last backup and
  hasn't changed since, the new backup keeps its contents. If the list of what's
  in a folder is itself only online, nothing in that folder is backed up. To back
  up everything, have the cloud program keep the files on this computer.
- On Linux, Kauri can't tell which files of a mounted cloud folder are only
  online, so a backup downloads them. Exclude such a folder if you don't want that.
- Files and folders whose names end in `.kopia-entry`, or on Linux aren't valid
  UTF-8, can't be backed up. On Windows, neither can names that end in a dot or a
  space, if Kauri reads the files without a snapshot. Kauri leaves all of these out
  and names them.
- In the folder that holds the backups, a link to a folder outside it doesn't work.
- Windows allows one login for each file server, so Kauri can't use two different
  users on the same server at once.
- The `kopia` tool gives a restored folder the modified time of the newest file
  inside it. Kauri restores the folder's own time.
- Each computer that shares a repository needs its own name. Kauri remembers the
  name a computer had when it got its first repository. If you copy a computer
  after that, both use that name, and a job's rules for deleting old backups count
  the backups of both as one.
- On Linux, Kauri refuses to back up `/` as a whole, because `/proc` and `/sys`
  are in it. List the folders you need instead, such as `/home` and `/etc`.
- If a mounted network folder on Linux stops answering, a backup can wait for it
  without end, and other jobs wait too. `kauri status` shows since when a job has
  been running.

## Try it

In one administrator prompt (root on Linux), start the service:

```sh
go build ./cmd/kauri
sudo ./kauri service run
```

In another:

```sh
sudo ./kauri repo create disk --path /mnt/usb/kauri --kit recovery-kit.txt
sudo ./kauri job set docs --repo disk --source ~/Documents \
    --schedule "daily 02:00" --keep-daily 7 --keep-weekly 4
sudo ./kauri backup docs
sudo ./kauri backups disk
sudo ./kauri restore disk BACKUP-ID ~/restored
```

On Windows, a file share works too. Kauri asks for the password:

```sh
kauri repo create nas --path \\nas\backup\kauri --smb-user NAS\me --kit recovery-kit.txt
```

A job can leave files out, with patterns like those in a `.gitignore` file:

```sh
sudo ./kauri job set docs --repo disk --source ~/Documents \
    --exclude "*.tmp" --exclude "node_modules/"
```

A folder that is left out is left out as a whole. To keep one file in it, leave out
what it holds instead: `--exclude '/cache/*' --exclude '!/cache/keep.txt'`.

The target folder must exist and be empty. The recovery kit holds the only key
to your backups, and the commands to restore them without Kauri. Kauri won't use
a repository until you have typed part of the key back from your saved copy.
`kauri help` lists every command.

If a computer is lost, its kit is enough to restore on another one, without
setting anything up there. The first command lists the backups:

```sh
sudo ./kauri restore --kit recovery-kit.txt
sudo ./kauri restore --kit recovery-kit.txt BACKUP-ID ~/restored
```

Add `--path FOLDER` if the backup disk has another drive letter or mount point.
This never changes anything on the backup disk.

Disks fail, and files on them go missing. To find out whether the backups can
still be restored:

```sh
sudo ./kauri check disk
sudo ./kauri check disk --full
```

The first command reads the folders in every backup, and looks up whether the
repository still has all the data of each file. It's quick, and Kauri also does it
by itself every week, for each repository with a job that has run. It can't see
whether data has changed on the disk. `--full` can, because it reads everything.
That can take hours, and S3 storage may charge for the download. Neither changes
anything. Both list the files that can't be restored, and `kauri status` keeps
warning about them. With only a recovery kit, use `--kit recovery-kit.txt` instead
of the name.

A check also lists backups that this computer made and that are gone from the
repository, though Kauri didn't delete them. If someone did that on purpose,
`sudo ./kauri check disk --accept-missing` stops the warning. A recovery kit
doesn't know what there was. So look at the dates of the newest backups, which
each check prints.

Another backup doesn't repair a damaged repository. Make a new one in another place
for new backups, and keep the old one for what it still has.

To let people who aren't administrators see how the jobs are doing and start
them, make a group on the computer itself, `kauri` on Linux or `Kauri Operators`
on Windows, add them to it, and restart the service. Kauri's window shows the
commands for it. Any program they run can do the same, including
malware, so they can only start jobs whose rules keep good backups for about a
week no matter how often a job runs, such as `--keep-daily 7`. They can still
fill up the backup disk sooner. They can't restore, change settings or see the
names of folders.

### The window

There is also a window. It shows how the jobs are doing, starts them, restores
files, also with only a recovery kit, and sets up backups. For everything else, such
as leaving files out, use the command line.

On Windows, the installer puts it in the Start menu as Kauri. To leave it out, such
as on a server without a desktop, install with
`msiexec /i FILE.msi ADDLOCAL=Kauri`. On Linux, it's the package `kauri-gui`, which
needs an Intel or AMD processor, and Qt 6.4 or later, such as in Debian 12, Ubuntu
24.04 and Fedora.

The window never has administrator rights itself. For each thing that needs them,
it starts one `kauri` command, and an administrator has to approve that. The
question shows the whole command, so read it: any program you run can ask for the
same. Passwords and recovery keys are never in it.

## Build and test

You need Go 1.26 or later. If yours is older than the toolchain named in
`go.mod`, Go downloads that toolchain by default.

```sh
go build ./...
go vet ./...
go test ./...
```

Some tests are skipped unless you turn them on with an environment variable:

| Variable | Effect |
| --- | --- |
| `KAURI_STOCK_KOPIA` | Absolute path to an [official Kopia v0.23.1](https://github.com/kopia/kopia/releases/tag/v0.23.1) binary. Runs the tests that restore a Kauri backup with it. |
| `KAURI_TEST_VERSITYGW` | Absolute path to a [VersityGW v1.12.0](https://github.com/versity/versitygw/releases/tag/v1.12.0) binary. Runs the S3 tests, which start it as a local S3 server. |
| `KAURI_TEST_MINIO` | Absolute path to a [MinIO RELEASE.2025-09-07T16-13-09Z](https://github.com/minio/minio/releases/tag/RELEASE.2025-09-07T16-13-09Z) binary. Runs the S3 tests with it instead of VersityGW. |
| `KAURI_TEST_SMALL_DISK` | A folder on an otherwise empty disk of about 100 MB. Runs the test that fills it up. |
| `KAURI_TEST_MOVABLE_DISK` | A formatted disk that isn't mounted: a device on Linux, or a `\\?\Volume{GUID}\` name on Windows. The test mounts it in two places, which needs `sudo` without a password, or an administrator. |
| `KAURI_TEST_SNAPSHOTS` | Folders on disks that can make snapshots, such as `btrfs=/mnt/a:lvm=/mnt/b:zfs=/mnt/c`. The test makes and deletes files and snapshots there. Linux only, and needs root. |
| `KAURI_TEST_VSS=1` | Runs the Volume Shadow Copy tests, one of which installs a temporary Windows service. Windows only, and needs an administrator prompt. |
| `KAURI_TEST_SMB_SHARE`, `KAURI_TEST_SMB_USER`, `KAURI_TEST_SMB_PASSWORD` | A share such as `\\localhost\kauri` that only this user can open, and their login. Runs the tests that log in to it, two of them from a Windows service. Windows only, and needs an administrator prompt. |
| `KAURI_TEST_PKEXEC` | `yes` or `no`: what polkit is set up to answer without asking anyone. Runs the test that starts `kauri` as the window does. Linux only, and needs the `kauri` and `kauri-gui` packages. |
| `KAURI_TEST_MEMORY=1` | Measures the memory that the window uses when idle and with 10,000 backups. Needs `-tags qt`, and only counts when no other test runs: `go test -tags qt -run '^TestMemory$' ./cmd/kauri-gui`. |
| `KAURI_TEST_MOUNTED_SHARE` | A folder that a file share is mounted on. Runs the test that backs up to it. |
| `KAURI_TEST_BIG` | How many small files to use, at least 1000. Runs a test that backs up that many files and one very large one (44 KB for each small file), changes some and restores them, and prints times and memory use. 100000 needs about 11 GB of free disk space. Also needs `KAURI_STOCK_KOPIA`. |
| `KAURI_TEST_LONG` | A duration such as `45m`. Runs a test of a backup over a slow connection that lasts longer than that, with a checkpoint at that point. Also needs one of the S3 servers. |

CI runs all of them. MinIO, big and long backups, and installing on more Linux
distributions have their own workflow, which runs once a week, by hand, and for
changes to its own files.

### The window

`cmd/kauri-gui` is the only part that needs CGO, a C++ compiler and Qt 6.4 or
later (`qt6-base-dev` on Debian and Ubuntu), so it's only built when you ask for
it. The first build takes long, because the bindings to Qt are large:

```sh
go build -tags qt ./cmd/kauri-gui
go test -tags qt ./cmd/kauri-gui
go test -tags qt ./cmd/kauri-gui -args -pictures=FOLDER
```

On Windows, `packaging/get-qt.sh FOLDER` downloads Qt and the right compiler, and
prints the variables that Go needs for them.

The tests don't open windows on your screen. The last command saves pictures of
each one. To try the window without installing Kauri, start it with
`-test-kauri PATH`, the full path of a `kauri` program. That runs commands without
asking for approval, so without administrator rights.

### Installers

`packaging/build.sh VERSION linux|windows ARCH` puts installers in `dist/`. It
needs [go-licenses](https://github.com/google/go-licenses),
[cyclonedx-gomod](https://github.com/CycloneDX/cyclonedx-gomod), and
[nfpm](https://nfpm.goreleaser.com) for the `.deb` and `.rpm` packages or
[WiX 5](https://wixtoolset.org) for the `.msi`, which can only be built on
Windows. CI installs, upgrades and uninstalls them with
`packaging/test-install.sh`.

`packaging/build-gui.sh VERSION` makes the packages of the window for Linux.
`packaging/build-gui-windows.sh VERSION` makes the window for Windows with the files
of Qt that it needs, which `build.sh` then puts in the `.msi`. Those are exactly as
the Qt project published them: [QT-NOTICE.txt](packaging/QT-NOTICE.txt) has their
license and source.

Pushing a tag such as `v0.1.0-beta.1` publishes a pre-release: `.deb` and `.rpm`
packages for Intel and AMD (`amd64`) and for ARM (`arm64`), the window for Linux on
`amd64` only, and an `.msi` with the window for `amd64`, which Windows 11 on ARM can
run too. A `.cdx.json` file for each program lists the Go modules in it, in the
CycloneDX format. The packages aren't signed. GitHub records which workflow run and commit
each file came from;
[Testing the beta](docs/testing-the-beta.md#check-the-download) explains how to
check that.

### Module path

The Go module path is `github.com/j-stuff/kauri`, all lower case, even though
GitHub shows the repository as `J-Stuff/Kauri`. Go import paths are
case-sensitive, so use the lower-case form.

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md). To report a security problem, see
[SECURITY.md](SECURITY.md).

## License

Copyright The Kauri Authors

This program is free software: you can redistribute it and/or modify it under
the terms of the GNU Affero General Public License as published by the Free
Software Foundation, either version 3 of the License, or (at your option) any
later version.

This program is distributed in the hope that it will be useful, but WITHOUT ANY
WARRANTY; without even the implied warranty of MERCHANTABILITY or FITNESS FOR A
PARTICULAR PURPOSE. See the GNU Affero General Public License for more details.

The full text is in [LICENSE](LICENSE).

Kauri is not affiliated with or endorsed by the Kopia project.
