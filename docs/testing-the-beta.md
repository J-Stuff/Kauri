# Testing the beta

**Only use the beta for data that you have another copy of.** It is new software
and few people have used it.

This takes about 20 minutes. If something goes wrong or is hard to understand,
[open an issue](https://github.com/J-Stuff/Kauri/issues). Never paste your
recovery key or a password.

## 1. Install

Get the installer from the [releases page](https://github.com/J-Stuff/Kauri/releases).

**Windows 10 or 11, 64-bit:** open the `.msi` file. It isn't signed, so Windows
warns about an unknown publisher. To go on, choose **More info**, then **Run
anyway**. If you'd rather not, stop here: that's a sensible choice for unsigned
software. Then open a new prompt with **Run as administrator** and use it for the
commands below.

On Windows 11, **Smart App Control** may block Kauri completely, without a way to
allow only this program. To see whether it is on, open **Windows Security**, then
**App & browser control**. If it is on, test on another computer: don't turn it
off for Kauri.

**Debian or Ubuntu:** `sudo apt install ./kauri_VERSION_amd64.deb`

**Fedora, Red Hat or similar:** `sudo dnf install ./kauri-VERSION.x86_64.rpm`

Fedora 45 and later may refuse the package because it isn't signed. If you accept
that, install it with `sudo rpm -U --nosignature ./kauri-VERSION.x86_64.rpm`. This
skips the signature check for this one package only.

`kauri status` shows whether the service is running. On Linux, put `sudo` in front
of every `kauri` command.

## 2. Back up

Make an empty folder on another disk or a file share for the backups, then:

```sh
kauri repo create test --path BACKUP-FOLDER --kit recovery-kit.txt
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
- With backups on a USB disk, unplug it between backups. `kauri status` must say
  that the job was skipped, not that it worked. Plug it in again, with another
  drive letter if you can: the job must run within a minute or two.
- Restart the computer during a backup.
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

- S3 storage other than VersityGW, such as Amazon S3, Backblaze B2 or MinIO
- file shares on a real NAS: only Windows' own server and Samba, on the same
  computer
- Windows and Linux on ARM processors; there is an ARM package for Linux, but
  nobody has run it
- backups of more than a few hundred megabytes on Windows or Linux; 5 GB in
  100,000 files was tried, but only on a Mac
- backups that take more than a few minutes
- folders of the real OneDrive, Dropbox or another cloud program: only files that a
  test made with the same Windows functions
- Linux distributions other than Ubuntu and Red Hat Enterprise Linux 9
- Windows' own versions 10 and 11: the tests run on Windows Server
