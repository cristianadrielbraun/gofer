# Updating a Linux binary installation

Updating a binary installation means replacing the `gofer` executable while keeping its configuration and data. The commands below assume the [Linux service](./linux-service.md), with the binary in `~/gofer`, configuration in `/etc/gofer.env`, and the default `~/gofer/data` directory. Adjust these paths if yours differ. **Settings → About** shows when a new version is available.

Back up first. Once a newer version has updated the database, an older version can't open it, so the backup is your only way back. Read the [release notes](https://github.com/cristianadrielbraun/gofer/releases) for new or changed settings.

Download and unpack the new version, replacing `vX.Y.Z` with the chosen version:

```sh
VER=vX.Y.Z
ARCH=arm64  # use amd64 for an x86-64 Linux machine
cd ~
curl -fLO https://github.com/cristianadrielbraun/gofer/releases/download/$VER/gofer-$VER-linux-$ARCH.tar.gz &&
  tar xzf gofer-$VER-linux-$ARCH.tar.gz
```

To make sure the download is the one that was released, [check its signature](#checking-a-download) before you go on.

Then stop Gofer, back up, and replace the executable. The `&&` stops the chain at the first failed step, so the binary isn't replaced when the backup fails:

```sh
sudo systemctl stop gofer
BACKUP=~/gofer-backup-$(date +%Y%m%d-%H%M%S)
mkdir "$BACKUP" &&
  cp -a ~/gofer/data "$BACKUP/data" &&
  sudo cp -p /etc/gofer.env "$BACKUP/gofer.env" &&
  cp -p ~/gofer/gofer ~/gofer/gofer.old &&
  cp gofer-$VER-linux-$ARCH/gofer ~/gofer/gofer &&
  sudo systemctl start gofer
```

If a step fails, Gofer stays stopped. Fix the problem and run the block again, or start the old version with `sudo systemctl start gofer` (if the last copy failed, copy `gofer.old` back to `gofer` first).

Wait for Gofer to come up; migrations can make the first start take longer:

```sh
for i in $(seq 60); do curl -fsS http://127.0.0.1:8090/readyz && break; sleep 2; done
```

It prints `ok` once Gofer is ready. If it doesn't, check `journalctl -u gofer -n 50`.

To roll back, stop Gofer, restore the matching `data/` backup, configuration, and `gofer.old` executable, then start it again. Keep the failed version's data separately until you have verified the restore. For Docker upgrades, use the [Docker guide](./setup.md#docker).

## checking a download

Each release has a `checksums.txt` with the checksum of every archive. Releases after v0.28.0 also have a signature for it, `checksums.txt.asc`, made with the key that signs Gofer's release tags. Import that key once:

```sh
curl -fsS https://github.com/cristianadrielbraun.gpg | gpg --import
```

Then run this in the folder with the archive you downloaded, replacing `vX.Y.Z` with its version:

```sh
VER=vX.Y.Z
curl -fLO https://github.com/cristianadrielbraun/gofer/releases/download/$VER/checksums.txt &&
  curl -fLO https://github.com/cristianadrielbraun/gofer/releases/download/$VER/checksums.txt.asc &&
  gpg --verify checksums.txt.asc checksums.txt &&
  sha256sum --check --ignore-missing checksums.txt
```

`gpg` has to say `Good signature` and show this key: `FA32 7B61 2B95 9D44 AE2C  1A47 1672 522F 555E 9749`. It also warns that the key isn't certified, which only means that you haven't marked it as trusted yourself. `sha256sum` has to say `OK` after the archive's name. If anything differs, don't install the archive.
