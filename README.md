# fleetnfs

A small userspace NFS server for Linux. It is one static Go binary (3 MB) that speaks NFSv4.1 and 4.2 on a single TCP port, read-write, with no kernel nfsd, rpcbind or mountd. Idle, it uses about 4 MB of RAM.

It started as a fork of [tailscale/nfsv4](https://github.com/tailscale/nfsv4), a well-tested but read-only NFSv4.1 library. fleetnfs adds everything a writable server needs and a disk backend built for speed. The original README is kept in [UPSTREAM-README.md](UPSTREAM-README.md).

## Why it exists

The machines it was built for run a kernel without `CONFIG_NFSD` and without the NFSv3 client. Only the NFSv4.x client is built in. That rules out the kernel NFS server and every NFSv3-only userspace server (go-nfs, unfs3, nfsserve). The options left were:

| Option | Language | Protocol | Writes | Notes |
|---|---|---|---|---|
| NFS-Ganesha | C | v3, v4.0-4.2 | yes | Full featured, many packages and config, heavier |
| tailscale/nfsv4 | Go | v4.1, 4.2 | no | Clean, tested against the Linux and macOS clients |
| smallfz/libnfs-go | Go | v4.0 | partial | Experimental |
| embednfs | Rust | v4.1 | yes | macOS client first |
| anyvm-org/nfsd | Python | v3, v4.x | yes | One file, not built for speed |

tailscale/nfsv4 had the best protocol core (sessions, slot replay cache, delegations, conformance tests), so fleetnfs builds on it.

## What fleetnfs adds

- **Writes.** A `WriteFS` interface and the operations WRITE (unstable and FILE_SYNC), COMMIT, CREATE (directories, symlinks, FIFOs, sockets, devices), REMOVE, RENAME, LINK and SETATTR (mode, owner, group, size, atime, mtime). OPEN accepts write access and all create modes, including EXCLUSIVE4_1 with the verifier kept in the file times so a retransmitted create succeeds.
- **Real POSIX locks.** Upstream granted every lock as a read lock. fleetnfs tracks byte ranges per lock owner, splits and merges them like `fcntl`, and returns the conflicting lock with NFS4ERR_DENIED. SQLite works on the mount.
- **A disk backend built on kernel file handles (`diskfs`).** Filehandles come from `name_to_handle_at`, as with the kernel server and Ganesha's VFS backend, so they survive renames and server restarts. Upstream's example backend used paths and reopened the file for every READ.
  - Each filehandle carries an HMAC-SHA256 tag. `open_by_handle_at` can open any inode on the filesystem, so without the tag a client could forge a handle to a file outside the export.
  - Open descriptors are cached (LRU, 4096 by default). Reads use `pread` on a cached descriptor. Files are opened for writing only on the first write, so the server never makes a binary busy (ETXTBSY) for local users.
  - Each operation runs with the caller's AUTH_SYS identity through per-thread `setfsuid`, `setfsgid` and `setgroups`. The kernel checks permissions, and new files belong to the caller. Squash modes `none`, `root` and `all` are available.
- **A daemon (`cmd/fleetnfs`)** with a client network allowlist (loopback and the Tailscale ranges by default), a persistent filehandle key, and a systemd unit that keeps only the capabilities the server uses.

## Install

```sh
CGO_ENABLED=0 go build -trimpath -ldflags='-s -w' -o fleetnfs ./cmd/fleetnfs
sudo sh deploy/install.sh          # installs the binary, unit and /etc/default/fleetnfs
```

Settings live in `/etc/default/fleetnfs` (export path, listen address, allowed networks, squash). The filehandle key is `/var/lib/fleetnfs/handle.key`. Keep it: if it is lost, every client's filehandles go stale and clients must remount.

## Mount

Any Linux host with the NFSv4 client. `mount.nfs` (nfs-common) is not needed:

```sh
sudo mount -t nfs4 -o vers=4.2,port=2049,addr=SERVER_IP SERVER_IP:/ /mnt/nfs
```

`/etc/fstab`:

```
SERVER_IP:/  /mnt/nfs  nfs4  vers=4.2,port=2049,addr=SERVER_IP,_netdev,nofail  0  0
```

Docker volume (works in Swarm stacks too, the mount happens on the host):

```sh
docker volume create --driver local \
  --opt type=nfs4 --opt o=addr=SERVER_IP,vers=4.2,port=2049 --opt device=:/ nfsdata
```

```yaml
volumes:
  nfsdata:
    driver: local
    driver_opts: { type: nfs4, o: "addr=SERVER_IP,vers=4.2,port=2049", device: ":/" }
```

## Benchmarks

See [BENCHMARKS.md](BENCHMARKS.md).

## Limits

- One export per server process. Run more processes on other ports for more exports.
- AUTH_SYS only, no Kerberos: anyone allowed to connect can claim any uid. Keep the allowlist tight and use a private network such as Tailscale.
- No NFSv3 or NFSv4.0, no ACLs or extended attributes, no pNFS, no ALLOCATE, COPY or CLONE.
- No delegations on the disk backend, so clients revalidate their caches (close-to-open consistency, like most NFS setups).
- Objects on other filesystems mounted inside the export are hidden.
- NFS is sensitive to latency. Put the server near its clients: across a 160 ms link a single stream manages about 10 to 20 MB/s and small-file work is slow.

## License

BSD 3-Clause. Original code copyright Tailscale Inc & AUTHORS; additions copyright fleetnfs authors.
