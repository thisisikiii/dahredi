# Dahredi usage guide

This guide shows you how to run day-to-day storage work in Dahredi: sign in, add storage nodes, create shares with one or more replicas, mount them, and fail a share over to another node. It covers the web console first, then the same jobs through the API and MCP.

It describes Dahredi v0.1.6. The README covers building and installing the hub.

## 1. Terms

| Term | Meaning |
|---|---|
| Node | A machine that runs `dahredi node`. It serves NFS on TCP 2049 and an agent API on TCP 7049. Each share is a directory under `/data/dahredi`. |
| Site | A label you give a node, such as `site-a`. Put nodes of one location or provider in the same site. |
| Hub | The control plane (`dahredi hub`). It runs the console, the JSON API and MCP. Nodes keep serving NFS while the hub is down. |
| Share | A directory that apps mount over NFS. One node holds the live copy. |
| Primary | The node that holds the live copy of a share. Apps mount the share from the primary. |
| Replica | Another node that keeps a full copy of a share. A share can have any number of replicas. |
| Sync | One pass that copies changes from the primary to every replica. The hub runs one about 5 to 10 seconds after writes to a share stop, at least once a minute during steady writing, and every 5 minutes by default (`-sync-every`). Sync after writes needs v0.1.6 on the primary node; an older primary syncs on the schedule only. |
| Promote | Make a replica the primary. The old primary becomes a replica. |

## 2. Sign in

Open the hub address, for example `https://dahredi.thiscloud.site`.

- **Sign in with Google.** Press the button and pick your Google account. Only emails on the hub's `-oidc-allow` list get in. The session lasts 30 days, so a phone stays signed in.
- **Admin token.** Open "Use the admin token instead", paste the token and press Sign in. The token lives in `admin.token` in the hub's data directory. The browser keeps it in local storage until you sign out.

Sign out with the arrow button at the top right. The moon button switches between light and dark theme.

> If Google answers "Access blocked", the OAuth consent screen is in Testing and your email is not a test user. Add it under Google Auth Platform, Audience, Test users.

## 3. Add a storage node

1. Open **Storage nodes**.
2. Fill in the node name, its site and its private IP. A Tailscale address works well.
3. Press **Add node**. The console prints a one-line installer.
4. Run the installer as root on that machine:

```sh
curl -fsSL https://dahredi.thiscloud.site/install.sh | sudo sh -s -- <agent-token>
```

The installer puts the binary in `/usr/local/bin`, writes the agent token and starts the `dahredi-node` systemd service. The node turns **online** in the console within a few seconds.

The console shows the agent token once. Press **Install command** later to print a fresh command for the same node.

## 4. Create a share

1. Press **New share**.
2. Enter a name: lowercase letters, digits and dashes, up to 40 characters. The name becomes the export path `/name`.
3. In **Store on**, pick the primary node. Choose one in the same site as the apps that will mount the share, because NFS pays the network round trip on every file operation.
4. Under **Replicas**, the console proposes one node in another site. Press **+ Add replica** to add another row, and pick a node in each row. A node chosen in one row disappears from the other rows. Press the × next to a row to drop it. Leave no rows for a single copy.
5. Press **Create share**.

The hub creates the share directory on the primary and on every replica. The first sync runs after the first write, or press **Sync now**.

How many replicas? Each replica holds the whole share, so it costs that much disk on each node. Two replicas in two other sites keep the data alive when any two of the three sites fail.

## 5. Mount a share

Press **Mount** on the share. The dialog has four ready-to-copy forms:

- **Linux CLI**:

```sh
sudo mkdir -p /mnt/app-data
sudo mount -t nfs4 -o vers=4.2,port=2049,addr=100.105.162.60 100.105.162.60:/app-data /mnt/app-data
```

- **/etc/fstab**: a line with `_netdev,nofail`, so boot does not hang while the node is away.
- **Docker volume**: `docker volume create --driver local --opt type=nfs4 ...`
- **Compose**: a `volumes:` block for `docker compose` or a Swarm stack.

The client needs the Linux NFSv4 client only. You need no rpcbind, mountd or `nfs-utils` server parts.

Always mount from the **primary**. A replica holds a copy for failover, and the next sync overwrites any change you make on it.

## 6. Manage files

Click a share name. The detail panel lists folders and files on the primary. Click a folder to open it. Every change you make here lands on the primary, and the replicas pick it up a few seconds later.

- **Edit**: click a file to open it in the editor under the list. Press **Save** or Ctrl+S. A dot after the name marks unsaved changes. The editor keeps the file's permissions, so a script stays executable. **Wrap** toggles line wrap and **Copy all** copies the text. Binary files and files over 2 MB do not open in the editor; press **Download** to get them.
- **New file or folder**: press **+ File** or **+ Folder** and type a name. A new file opens in the editor.
- **Copy and move**: press **Copy** or **Cut** on a row, open the target folder, and press **Paste**. If the name is taken, a copy gets a new name such as `report copy.txt`. Paste works inside the same share, and it never overwrites a file. The × next to Paste clears the clipboard.
- **Rename**: press **Rename** and type a new path inside the share. A path with folders moves the item there and creates missing folders.
- **Upload**: pick a file and press **Upload here**.
- **Delete**: press **Delete** on a row. A folder goes with everything inside.

Copy, Cut, Paste, Rename and + Folder need v0.1.4 on the primary node. Upgrade an older node with its install command.

## 7. Manage replicas

The **Replicas** column lists every replica of a share, each with its site and its own last sync, for example `site-b · 3m ago`. A red line means the last sync to that replica failed, followed by the error.

- **Add a replica**: pick a node in the **+ Add replica…** list under the replicas. The hub creates the share directory there and starts a first sync at once.
- **Remove a replica**: press the × next to it and confirm. The hub stops updating that node. The copy stays on its disk until you delete it by hand.
- **Sync now**: copies changes to every replica in parallel. The **Last sync** column turns red when any replica fails.

The overview's **Replica sync** card counts shares whose last pass succeeded on all their replicas.

## 8. Fail over

Press **Promote…** on the share. With more than one replica, pick the new primary in **New primary**. The list shows each replica's last sync, so pick the freshest one.

What the hub does:

1. It asks the current primary for its health.
2. If the primary answers, the hub runs a final sync to the chosen replica first, so you lose no completed write. If that sync fails, the hub stops and promotes nothing.
3. If a sync is running, the hub waits up to a minute for it to end and then runs the final sync. If it is still running after a minute, the hub promotes nothing and asks you to try again.
4. If the primary does not answer within 4 seconds, the hub promotes right away. You lose the writes made since the last sync to that replica, usually the last few seconds.
5. The chosen replica becomes the primary. The old primary joins the replicas, and the next sync overwrites it from the new primary.

After a promote, remount the share on every client from the new primary. Press **Mount** to get the new commands. NFS clients do not follow a promote by themselves.

Plan for it:

- Stop the apps that write to the share before a planned failover, so the final sync catches every write.
- A primary that hangs (frozen, not crashed) counts as down. Clients that still mount it may finish their writes there once it wakes up, and the next sync deletes them. Stop the node service on a hung primary, or cut its clients off, before you promote.
- After an unplanned failover, check the old primary before it comes back. The next sync replaces its files with the new primary's. Copy out anything you need from it first.

## 9. Delete a share or remove a node

- **Delete share**: type the share name to confirm. The hub deletes the share and every file in it on the primary and on every replica. You cannot undo it.
- **Remove node**: the hub forgets the node. Its data stays on the machine and its service keeps running until you stop it with `sudo systemctl disable --now dahredi-node`. The hub refuses to remove a node that still holds a share as primary or replica.

## 10. API and MCP

Scripts and agents use the admin token. The Google session works only in the console.

### JSON API

```sh
H=https://dahredi.thiscloud.site
T=$(cat ~/.dahredi-admin)

# create a share on rizqime with two replicas
curl -H "Authorization: Bearer $T" -H 'Content-Type: application/json' \
  -X POST $H/api/shares -d '{"name":"app-data","server":"rizqime","replicas":["callipshot","sideskrin"]}'

# add one replica, or set the whole list
curl -H "Authorization: Bearer $T" -X PATCH $H/api/shares/app-data -d '{"replica":"ikiiibox"}'
curl -H "Authorization: Bearer $T" -X PATCH $H/api/shares/app-data -d '{"replicas":["callipshot"]}'

# sync now, then promote sideskrin
curl -H "Authorization: Bearer $T" -X POST $H/api/shares/app-data/sync
curl -H "Authorization: Bearer $T" -X POST "$H/api/shares/app-data/promote?replica=sideskrin"
```

| Call | Does |
|---|---|
| `GET /api/servers` | nodes with site, address, health and free space |
| `GET /api/shares` | shares with primary, `replicas`, `replicaSites`, per-replica `syncs`, usage and mount commands |
| `POST /api/shares` | create: `name`, `server`, `replicas` (list) |
| `PATCH /api/shares/{name}` | `replicas` sets the list, `replica` adds one, `{"replica":""}` stops all replication |
| `POST /api/shares/{name}/sync` | sync to all replicas now |
| `POST /api/shares/{name}/promote?replica=x` | fail over to x (default: the first replica) |
| `DELETE /api/shares/{name}?confirm={name}` | delete everywhere |
| `GET`, `PUT`, `DELETE /api/shares/{name}/file?path=p` | read, write or delete a file on the primary |
| `POST /api/shares/{name}/fs` | `{"op":"copy"\|"move","from":"a","to":"b"}` or `{"op":"mkdir","to":"d"}`; refuses to overwrite |

`GET /api/shares` still returns `replica` and `replicaSite` with the first replica, so clients written for v0.1.x keep working.

### MCP

The hub serves MCP at `/mcp` with the admin token as a Bearer header, or at `/mcp/<admin-token>` for clients that cannot set headers.

| Tool | Does |
|---|---|
| `list_servers`, `list_shares` | read the fleet and the shares, with mount commands |
| `create_share` | `name`, `server`, optional `replicas` (comma list) |
| `add_replica`, `remove_replica` | change one replica of a share |
| `sync_share` | sync to all replicas now |
| `promote_replica` | fail over, optional `replica` to pick the new primary |
| `delete_share` | delete everywhere, needs `confirm` equal to the share name |
| `list_files`, `read_file`, `write_file`, `delete_file` | work with files on the primary |

`set_replica` stays for older clients. It adds a replica, or stops all replication when you pass an empty one.

## 11. Troubleshooting

| You see | Check |
|---|---|
| Node **offline** | `systemctl status dahredi-node` on it; the hub must reach TCP 7049 over the tailnet. |
| Hub cannot reach a node on its own host | Add the Docker bridge subnet (Swarm: `docker_gwbridge`, often `172.18.0.0/16`) to that node's `-allow`. |
| Replica line red | Read the error after the site. The replica pulls from the primary on TCP 7049, so the replica must reach the primary too. |
| Promote refused: "final sync before promote failed" | The primary is up but the sync failed. Fix the sync, or stop the primary's node service if you must fail over now. |
| `mount` hangs | Port 2049 blocked, or the client is outside the node's `-allow` networks. |
| Old console look after an upgrade | Reload the page once. Cloudflare can keep CSS for up to 4 hours. |

## 12. Quick reference

| Task | Console | MCP |
|---|---|---|
| New share with 2 replicas | New share, + Add replica twice | `create_share` with `replicas` |
| Add a replica | + Add replica… under the replicas | `add_replica` |
| Remove a replica | × next to it | `remove_replica` |
| Copy now | Sync now | `sync_share` |
| Fail over | Promote…, pick the new primary | `promote_replica` |
| Mount commands | Mount | `list_shares` |
| Edit a file | click it, Ctrl+S | `read_file`, `write_file` |
| Copy or move files | Copy or Cut, then Paste | none |
