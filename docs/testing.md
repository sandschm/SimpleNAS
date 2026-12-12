# Testing SimpleNAS without (or before) a Raspberry Pi

## Unit tests and type check

```bash
make test
```

## Frontend against the mock API

```bash
make web && make mock            # http://localhost:8080, login admin / <anything>
cd web && VITE_API_TARGET=http://localhost:8080 npm run dev
```

## Full stack in an arm64 Ubuntu VM

Any Ubuntu Server 24.04 arm64 VM (UTM, Multipass, Parallels) works. Copy the repository in and run `sudo ./install.sh -y --no-disable-services`.

Fake disks for the storage/RAID features:

```bash
for i in 1 2 3; do truncate -s 2G /var/tmp/disk$i.img; losetup -fP /var/tmp/disk$i.img; done
sudo systemctl edit simplenas   # add: [Service] Environment=SIMPLENAS_SHOW_LOOP=1
sudo systemctl restart simplenas
```

Loop devices then appear under *Storage → Drives* and can be formatted, mounted, combined into RAID arrays and shared.

## On the Pi

```bash
journalctl -u simplenas -f                  # daemon log
sudo testparm -s                            # validate smb.conf
getent passwd <user>; id <user>             # SSSD resolution
smbclient -L localhost -U <user>            # SMB login with an LDAP user
ldapsearch -x -H ldaps://localhost -b dc=simplenas,dc=lan '(uid=*)' uid
cat /proc/mdstat; sudo mdadm --detail /dev/md127
```
