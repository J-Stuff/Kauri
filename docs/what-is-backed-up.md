# What a backup holds

A backup holds the folders you name, with everything in them that Kauri can read:
the contents of files, their names, permissions and modified times, links, and on
Linux the number of each owner and group. `kauri backup` names what it had to leave
out. It still counts as done then, also for a script that looks at the exit code.

## What isn't kept

- **Extra details of files.** On Windows, that's who may open a file (NTFS
  permissions), the hidden and system marks, the created time and alternate data
  streams. On Linux, it's extended attributes, access control lists and SELinux
  labels. After restoring to Windows, files get the permissions of the folder they
  are restored to.
- **Hard links.** A file with several names is restored as separate files with the
  same contents, so it can need more space.
- **Empty parts of sparse files.** A file that is 1 TB long but mostly empty, such
  as a virtual disk, is read and restored at its full length. The empty parts take
  almost no space in the backup, but such a file is slow, and other jobs wait for it.
- **Setuid and setgid marks, when an administrator only approved the restore**, in
  Kauri's window or through `pkexec`. They let a program run with more rights than
  those of whoever starts it. Kauri names the files that lost them. A restore with
  `sudo kauri` in a terminal keeps them.
- **Sockets, named pipes and devices** on Linux. They have no contents. Kauri leaves
  them out without a message.
- **Folders whose names start with `.kauri-snap-`.** Kauri uses them for its own
  snapshots.

Kauri doesn't make images of whole disks, and can't restore a system that starts
from one.

## Which backups are kept

Without a `--keep` option, all of them. With one, Kauri deletes the backups that no
option covers, but always keeps:

- the newest backup
- the newest of those with the fewest files left out
- the last one with more than twice as many files as the newest, for 30 days. A
  folder that suddenly has far fewer files can mean that a disk isn't mounted, and
  Kauri warns about that in every backup.

An option counts only periods that have a backup. `--keep-daily 7` keeps the last
backup of each of the last seven days with one, even if the computer was off for a
year in between. After an empty backup, or one that failed, nothing is deleted.

## Good to know

- Most backups read only the files whose size or time has changed. The first backup
  in each month reads all of them, because a program can change a file without
  changing either. So that one takes longer.
- If several computers share a repository, the first one also does its upkeep, which
  is what frees the space of deleted backups. If that computer is gone, the others
  keep working, but the repository only grows.
- The recovery kit names the place of the backups as this computer sees it. For a
  mounted file share that is the folder it's mounted on, so write down the server
  and the share too.
