# Testing the beta

**Only use the beta for data that you have another copy of.** It is new software
and few people have used it.

This takes about 20 minutes. If something goes wrong or is hard to understand,
[open an issue](https://github.com/J-Stuff/Kauri/issues). Never paste your
recovery key or a password.

## 1. Install

Get the installer from the [releases page](https://github.com/J-Stuff/Kauri/releases).
[Check the download](#check-the-download) below explains how to see where it came
from before you install it.

**Windows 10 or 11 on an Intel or AMD processor, or Windows 11 on ARM:** open the
`.msi` file. There is one for all of them. It isn't signed, so Windows warns about
an unknown publisher. To go on, choose **More info**, then **Run anyway**. If you'd
rather not, stop here: that's a sensible choice for unsigned software. Then open a
new prompt with **Run as administrator** and use it for the commands below. **Kauri**
in the Start menu opens the window.

On Windows 11, **Smart App Control** may block Kauri completely, without a way to
allow only this program. To see whether it is on, open **Windows Security**, then
**App & browser control**. If it is on, test on another computer: don't turn it
off for Kauri.

On Linux, the commands below are for Intel and AMD processors. On ARM, take the
file with `arm64` or `aarch64` in its name instead.

**Debian or Ubuntu:** `sudo apt install ./kauri_VERSION_amd64.deb`

**Fedora, Red Hat or similar:** `sudo dnf install ./kauri-VERSION.x86_64.rpm`

Fedora 45 and later may refuse the package because it isn't signed. If you accept
that, install it with `sudo rpm -U --nosignature ./kauri-VERSION.x86_64.rpm`. This
skips the signature check for this one package only.

**The window on Linux:** install `kauri-gui` the same way, together with `kauri`. It
needs an Intel or AMD processor, and Debian 12, Ubuntu 24.04, a recent Fedora or
something newer.

`rpm` doesn't install what the window needs. So on Fedora 45 and later, first run
`sudo dnf install polkit qt6-qtbase-gui`, and then
`sudo rpm -U --nosignature ./kauri-VERSION.x86_64.rpm ./kauri-gui-VERSION.x86_64.rpm`.

`kauri status` shows whether the service is running. On Linux, put `sudo` in front
of every `kauri` command. The window can do the steps below too, except those in
part 4 that need a prompt.

**From an earlier beta:** install the new version over the old one. Your settings,
keys and backups stay. If a recovery kit from 0.1.0-beta.1 is for S3 storage, save a
new one with `kauri repo kit NAME --kit FILE`: the old one has a command without your
S3 keys, which doesn't work.

### Check the download

You can check that a file was made by a workflow in Kauri's repository on GitHub,
and that nobody changed it since. You need the [GitHub CLI](https://cli.github.com)
and a GitHub account. Log in once with `gh auth login`, then run this in the folder
with the download:

```sh
gh attestation verify FILE --repo J-Stuff/Kauri
```

It should say that the verification succeeded. If it fails, don't install the file.
The first two betas, 0.1.0-beta.1 and 0.1.0-beta.2, are older than this check, so it
always fails for them.

This isn't a signature on the installer: Windows and Fedora still warn. It tells you
where the file came from, not that Kauri has no bugs.

## 2. Back up

Make an empty folder on another disk or a file share for the backups, then:

```sh
kauri repo create test --path BACKUP-FOLDER --kit recovery-kit.txt
```

On Windows, give the kit a full path, such as
`--kit C:\Users\YOU\Documents\recovery-kit.txt`, and a file share its full name and
a login. A drive letter for a share doesn't work, because the service doesn't have
it. On Linux, mount the share and use its folder.

```sh
kauri repo create test --path \\nas\backup\kauri --smb-user NAS\me --kit KIT-FILE
```

For S3 storage, Kauri asks for the keys. Some servers also need `--s3-region`.

```sh
kauri repo create test --s3-endpoint SERVER --s3-bucket BUCKET --kit KIT-FILE
```

Save the recovery kit somewhere else, such as on paper or in a password manager.
Kauri asks for a part of the key from that copy. Then pick a folder to back up:

```sh
kauri job set docs --repo test --source YOUR-FOLDER --schedule "every 1h" --keep-hourly 24
kauri backup docs
kauri backups test
```

`--keep-hourly 24` deletes older backups of this folder. Leave out every `--keep`
option to keep them all. Kauri always keeps the newest backup, and the newest of
those with the fewest files left out.

## 3. Restore

Use an ID from the list, and a folder that doesn't exist yet:

```sh
kauri restore test BACKUP-ID RESTORE-FOLDER
```

Compare the restored files with the originals. Then follow the recovery kit, if
possible on another computer: first **To restore with Kauri**, then **To restore
without Kauri**. The second matters most: your backups must never depend on Kauri.

## 4. Try to break it

- Change, add and delete files, and back up again.
- Unplug the disk, or turn off the file share, during a backup. The backup must
  fail, say why, and work again once the disk is back. A failed job runs again
  within the hour, but only for the folders that failed.
- With backups on a USB disk, unplug it and wait until the next backup is due, up
  to an hour here. `kauri status` must then say that the job was skipped, not that
  it worked. Plug it in again, with another drive letter if you can: the job must
  run within a minute or two.
- Restart the computer during a backup.
- Run `kauri check test`, and `kauri check test --full`. Both must find nothing
  wrong. Then damage the backups on purpose: make a new repository for this, back up
  to it, and delete one of the folders in it whose name starts with `p`. `kauri check`
  must now fail and say which files are lost, and `kauri status` must show a warning.
  Another backup doesn't repair this, so delete that repository when you're done.
- Look at what `kauri backup` says about a snapshot. If it read the files from one,
  back up a folder while a program changes the files in it, such as a mail program
  or a database, and restore it.
- On Windows, back up a OneDrive or Dropbox folder in which some files are on this
  computer and some only online. Kauri must back up the first and name the second,
  and the cloud program must not start to download anything.
- Leave it for a day, and check with `kauri status` that the schedule was kept.

## 5. Uninstall

Use **Installed apps** on Windows, `sudo apt remove kauri`, or
`sudo dnf remove kauri`. Your backups stay where they are. So do Kauri's settings
and keys, in `C:\ProgramData\Kauri` or `/var/lib/kauri`. Before you delete that
folder, make sure that you still have your recovery kits.

On Windows, installing a newer version turns the Kauri service on again if you had
disabled it.

## Reporting a problem

Say which system you use, what you did, and what `kauri version` prints. Add the
service's log, after taking out anything private, such as names of folders:

- Windows: Event Viewer, **Windows Logs**, **Application**, source **Kauri**
- Linux: `sudo journalctl --unit kauri`

## Not tested yet

- the window by people: only automatic tests have used it, and none with a screen
  reader
- the window on Windows with its question for approval (UAC), over Remote Desktop, on
  more than one screen, or by someone who isn't an administrator
- S3 storage from a cloud provider, such as Amazon S3 or Backblaze B2: only the
  servers VersityGW and MinIO, on the same computer
- file shares on a real NAS: only Windows' own server and Samba, on the same
  computer
- Windows and Linux on ARM processors by people: only automatic tests have run
  there
- upgrading from the first beta on an ARM processor
- backups of more than about 5 GB or 100,000 files
- backups that take more than about an hour
- folders of the real OneDrive, Dropbox or another cloud program: only files that a
  test made with the same Windows functions
- Linux distributions other than Ubuntu, Debian 12 and 13, Fedora 45, Red Hat
  Enterprise Linux 9, AlmaLinux 10 and openSUSE Leap 16.1; all but Ubuntu were
  only tried in containers
- Windows 10, and Windows 11 on an Intel or AMD processor: the tests run on
  Windows Server, and on Windows 11 with an ARM processor
