# Benchmarks

Measured on 2026-12-05 on InstaBox microVMs (4 vCPU, 8 GB RAM, Debian 13, kernel 6.18). Client and servers used the Linux kernel NFS client with `vers=4.2`, `rsize=wsize=1 MiB`. The reference is NFS-Ganesha 6.5 (Debian package, VFS backend, NFSv4 only, `No_Root_Squash`) exporting a directory on the same disk.

## Loopback, same machine

Client and server on one VM, so the network is out of the picture and the numbers show server cost. Each test ran 3 times, alternating servers. The table shows the median.

| Test | fleetnfs | Ganesha |
|---|---|---|
| Write 1 GiB, `conv=fsync` | 0.42 s | 0.46 s |
| Read 1 GiB, caches dropped | 0.52 s | 0.32 s |
| Create 2000 small files (shell loop) | 0.83 s | 0.91 s |
| `ls -lR` of 2000 files, caches dropped | 0.02 s | 0.09 s |
| `rm -rf` 2000 files | 0.28 s | 0.26 s |
| SQLite, 300 inserts each committed | 0.56 s | 0.54 s |
| Server RSS during the tests | 13 to 19 MB | 135 to 146 MB |
| Server RSS at idle after start | 4 MB | 8 MB |

Server CPU time was within about 15% between the two in every round.

Summary: fleetnfs matches Ganesha on writes, creates, deletes and synced SQLite commits. It lists directories with attributes 4.5 times faster and uses 8 to 10 times less memory. Ganesha reads cold large files faster over loopback (3.2 GB/s against 2 GB/s). Two read-path changes made after this run (no zeroing of READ buffers, sequential and prefetch advice on file descriptors) measured 0.46 to 0.56 s, which is within noise of the result above. A GOGC=400 setting looked like it closed the gap in one run but not in a full 3-round run, and it raised RSS to about 100 MB, so it was not kept.

## Across the network

Over Tailscale between two machines in the same datacenter (about 1 ms round trip):

| Test | fleetnfs | Ganesha |
|---|---|---|
| Create 2000 small files | 2.9 to 3.2 s | 2.8 to 3.2 s |
| `ls -lR` of 2000 files | 0.02 s | 0.83 to 1.04 s |
| `rm -rf` 2000 files | 1.7 s | 1.5 to 1.6 s |
| SQLite, 300 synced commits | 2.5 s | not valid (Ganesha refused `rm` in the sticky test directory, so the test file already existed) |

Large sequential writes over this path were limited by the hosts' network, not the servers: a plain TCP stream between the two machines started near 155 MB/s and dropped below 6 MB/s after a burst. Both servers showed the same slowdown.

Between datacenters at 160 ms round trip, fleetnfs gave 19 MB/s for a synced 256 MiB write and 10 MB/s for a cold read, and small-file work was very slow. NFS needs the server near its clients.

## How to reproduce

The scripts used are in the session notes. In short, mount both servers, then for each test drop caches (`echo 3 > /proc/sys/vm/drop_caches`) and time `dd`, a shell loop of `echo > file`, `ls -lR`, `rm -rf` and a Python SQLite loop. Server CPU comes from `/proc/<pid>/stat` fields 14 and 15, memory from `ps -o rss`.
