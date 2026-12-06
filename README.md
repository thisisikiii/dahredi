# Dahredi

Dahredi is a small NFS storage system for machines spread over several sites. You run one storage node on each machine that should hold data, and one hub that knows where every share lives. You pick the node for each share, and you can give a share async replicas on as many other nodes as you like.

New here? Read the [usage guide](docs/GUIDE.md) for day-to-day work in the console, the API and MCP.

One static Go binary does both jobs. A node idles at about 4 MB of memory and stays under 20 MB under load.

- **Node** (`dahredi node`): a userspace NFSv4.1/4.2 server on TCP 2049 plus a small agent API on TCP 7049. Each share is a directory under `/data/dahredi`.
- **Hub** (`dahredi hub`): web console, JSON API and an MCP endpoint. It creates shares on the node you choose, mirrors shares to their replicas a few seconds after each write and every 5 minutes, and promotes a replica when you ask. Nodes keep serving NFS while the hub is down.

## Why userspace NFS

Dahredi targets hosts where the kernel NFS server is missing or off limits: microVMs, containers' hosts you do not control, minimal cloud kernels. The Linux NFSv4 client is enough on the client side. Dahredi speaks NFSv4.1 and 4.2 on a single port, so you need no rpcbind, mountd or `nfs-utils`.

The protocol core is a fork of [tailscale/nfsv4](https://github.com/tailscale/nfsv4) (BSD-3-Clause), a read-only NFSv4.1 server in Go. Dahredi adds:

- Writes: WRITE, COMMIT, CREATE, REMOVE, RENAME, LINK, SETATTR, and OPEN with every create mode, including EXCLUSIVE4_1.
- POSIX byte-range locks (LOCK, LOCKT, LOCKU) with real conflict replies, so SQLite and other `fcntl` users work.
- A disk backend that uses kernel file handles (`name_to_handle_at` / `open_by_handle_at`). Handles survive server restarts, and the server signs them with HMAC-SHA256 so a client cannot forge one.
- Per-request credentials: the server switches fsuid, fsgid and groups per thread, so the kernel enforces normal Unix permissions. Root squash is optional.
- A share layer, the agent API, replication, the hub and MCP.

## Quick start

Build:

```sh
CGO_ENABLED=0 go build -trimpath -ldflags='-s -w' -o dahredi ./cmd/dahredi
```

Run a hub (Docker):

```sh
docker build -t dahredi .
docker run -d --name dahredi-hub -p 8080:8080 -v dahredi-hub:/var/lib/dahredi-hub \
  dahredi hub -public-url https://dahredi.example.com
docker exec dahredi-hub cat /var/lib/dahredi-hub/admin.token   # scratch image: use docker cp if exec fails
```

Open the console, sign in with the admin token, and add a server with its name, site and private IP (a Tailscale address works well). The console shows a one-line installer for that server:

```sh
curl -fsSL https://dahredi.example.com/install.sh | sudo sh -s -- <agent-token>
```

The installer puts the binary in `/usr/local/bin`, writes the agent token, and starts the `dahredi-node` systemd service. Then create a share, pick its node and, if you want, press **+ Add replica** once per node that should keep a copy.

Mount a share on any Linux client:

```sh
sudo mkdir -p /mnt/app-data
sudo mount -t nfs4 -o vers=4.2,port=2049,addr=100.105.162.60 100.105.162.60:/app-data /mnt/app-data
```

Or as a Docker volume:

```sh
docker volume create --driver local --opt type=nfs4 \
  --opt o=addr=100.105.162.60,vers=4.2,port=2049 --opt device=:/app-data app-data
```

The console and the `list_shares` MCP tool print these commands for each share, including fstab and compose forms.

The console also manages a share's files on its primary: edit and save text files, create files and folders, copy, cut and paste, rename, upload, download and delete.

## Where your data lives

Each share lives on one node. An app on any machine can mount it, but NFS pays the round trip on every file operation, so put a share in the same site as the apps that use it. In our tests a 160 ms link gave 19 MB/s for writes and made small-file work slow.

A share can have any number of replicas. A sync runs a few seconds after writes to the share stop, whether they come over NFS or through the console, API or MCP, and every 5 minutes (`-sync-every`) as well. During steady writing the hub syncs at least once a minute. In each sync, each replica node pulls changed files from the primary and deletes what the primary deleted. The hub syncs all replicas of a share in parallel and shows each replica's last sync. With replicas in two other sites, the data survives the loss of any two of the three sites. If the primary site goes down:

- Apps that mount the share stall until it returns. Data written in the last sync interval stays on the primary.
- You can promote a replica from the console or MCP, and pick which one. If the primary still answers, the hub runs a final sync to that replica first. The old primary becomes a replica. Apps then mount from the new node.
- If the primary machine is lost for good, you lose at most the writes since the last sync.

Shares without a replica have one copy. Back them up.

## MCP

The hub serves MCP (Streamable HTTP, JSON responses) at `/mcp`. Send the admin token as a Bearer header, or use `/mcp/<admin-token>` for clients that cannot set headers.

Tools: `list_servers`, `list_shares`, `create_share`, `add_replica`, `remove_replica`, `set_replica`, `sync_share`, `promote_replica`, `delete_share`, `list_files`, `read_file`, `write_file`, `delete_file`.

## Sign in with Google (or another OpenID provider)

You can sign in to the console with SSO instead of pasting the admin token, which helps on a phone. Fleet, MCP clients and scripts keep using the admin token; SSO only covers the web console.

1. Create an OAuth client of type "Web application" (Google Cloud: APIs & Services, Credentials). Add the redirect URI `https://<your-hub>/auth/callback`.
2. Put the client secret in a file, for example a Docker secret: `printf %s '<secret>' | docker secret create dahredi_oidc_secret -`.
3. Start the hub with:

```sh
dahredi hub -public-url https://dahredi.example.com   -oidc-client-id <client-id>.apps.googleusercontent.com   -oidc-client-secret-file /run/secrets/dahredi_oidc_secret   -oidc-allow you@example.com,teammate@example.com
```

The sign-in page then shows "Sign in with Google", with the admin token folded underneath. Only verified emails on `-oidc-allow` get in. A session lasts 30 days in an HttpOnly cookie. Remove an email from `-oidc-allow` and restart to revoke it at once, or delete `session.key` in the hub's data directory to sign everyone out. For another provider, set `-oidc-issuer` to its issuer URL.

## Security

- Nodes accept NFS and agent connections only from loopback and the Tailscale ranges by default (`-allow`). NFS uses AUTH_SYS, like any NFSv4 server without Kerberos: anyone who can reach port 2049 can claim any UID. Keep nodes on a private network.
- If the hub runs in Docker on the same host as a node, its calls reach the node from the Docker bridge subnet. Add that subnet (for Swarm, `docker_gwbridge`, often `172.18.0.0/16`) to that node's `-allow`.
- The agent API needs the node's token. The hub stores node tokens in its state file (mode 600) and never shows them in the console after the install command.
- The hub API and MCP need the admin token. The console can also use an SSO session cookie, which the API accepts only together with a header a cross-site page cannot send; MCP never accepts the cookie. Put the hub behind HTTPS.
- Share paths go through Go's `os.Root`, so `..` and symlinks cannot leave a share.

## Node flags

| Flag | Default | Meaning |
|---|---|---|
| `-root` | `/data/dahredi` | directory that holds the shares |
| `-listen` | `:2049` | NFS address |
| `-api` | `:7049` | agent API address |
| `-allow` | loopback + Tailscale | client networks |
| `-squash` | `none` | `none`, `root` or `all` |
| `-ro` | off | serve read-only |
| `-memlimit` | `128` | Go memory limit in MiB |

## Benchmarks

Against NFS-Ganesha on the same VM, Dahredi matches it on writes, creates, deletes and synced SQLite commits, lists directories 4.5 times faster, and uses 8 to 10 times less memory. Ganesha reads cold large files faster over loopback. Details in [BENCHMARKS.md](BENCHMARKS.md).

## Limits

- Linux only (the disk backend uses Linux syscalls).
- No Kerberos, no NFSv3, no pNFS.
- Replication is async and one-way. Two nodes never accept writes for the same share at once.
- One hub. Its state is one JSON file; back up its volume.

## License

BSD-3-Clause. See [LICENSE](LICENSE). The NFSv4 protocol code comes from [tailscale/nfsv4](https://github.com/tailscale/nfsv4), copyright Tailscale Inc and contributors; [UPSTREAM-README.md](UPSTREAM-README.md) keeps its original README.
