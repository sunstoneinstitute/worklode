# Database backups

This page is for the person who runs a Worklode cluster. It covers how the
database is backed up, how to turn that on, how to read the nightly result,
and how to get the data back after a loss.

Worklode's data is one Postgres database, `worklode-postgres`, run by the
CloudNativePG operator (CNPG). With backups on, three things happen:

- **Continuously:** Postgres copies its write-ahead log (WAL, the record of
  every change) to a bucket. A WAL file is sent when it is full, or after five
  minutes. So a lost database costs about five minutes of work at most, as long
  as archiving works.
- **Daily at 03:15 UTC:** a full copy, the base backup. A restore starts from
  one and replays the WAL written after it. Copies are kept for 30 days.
- **Daily at 04:45 UTC:** the restore check. It restores the newest base backup
  and the WAL into a temporary database, compares every table with the live
  one, checks every table and index of the copy for damage, records the result,
  and deletes the temporary database.

The manifests are in `deploy/components/`: `postgres-backup` holds what both
clusters share, `postgres-backup-hzdev` and `postgres-backup-hzprod` hold each
cluster's bucket and credential, and `postgres-restore` is for a real restore.

## Never turn it on without a working credential

**Backups are off in both overlays until a person has proved the credential.**
If archiving is on and the credential is missing, wrong or refused, Postgres
keeps every WAL file it cannot send. They sit on the same 10 GB volume as the
data. When the volume is full, Postgres stops, and Worklode with it.

Nothing looks wrong while this happens: the cluster still reports "healthy" and
`Ready`. Only its `ContinuousArchiving` condition turns `False`. A database that
is written to all day produces at least one 16 MB file every five minutes,
about 4.6 GB a day, so the volume lasts about two days, and less under heavy
writes.

This is why the order below is: credential, proof, then the switch.

## What the cluster needs

| Needs | Why |
|---|---|
| CNPG operator 1.30 or later | the check's database role gets its login certificate from the operator (`DatabaseRole`) |
| The Barman Cloud plugin for CNPG, which needs cert-manager | it does the archiving. Operator 1.32 removes the older built-in way (`barmanObjectStore`), so it is not used here |
| Kubernetes 1.30 or later | the admission policy that limits what the check may create |

Check them:

```bash
kubectl get crd objectstores.barmancloud.cnpg.io databaseroles.postgresql.cnpg.io
kubectl get deployment -A | grep -E 'cnpg|cloudnative|barman'
```

If the first command reports `NotFound`, install what is missing before going
on. Without these types Flux cannot apply the overlay at all.

## Turn backups on

Do this once per cluster. On a database that already holds data (hzdev today),
follow the order exactly. On a first installation, use the shorter list under
"On a first installation".

### 1. Supply the credential

**hzdev.** Copy the 1Password item `cnpg-backup-gcs-key` into the vault
`hzdev-app-worklode`, with the same name and its key in the field `credential`.

**hzprod.** Decide the values marked `OWNER-CHOICE` in
`deploy/components/postgres-backup-hzprod/`:

- the bucket and its endpoint. Use a bucket that no development credential can
  write to or delete from.
- the secret store and the vault item that hold its access key.

CI refuses an overlay that turns hzprod's backups on while one is left.

### 2. Prove the credential first

This starts a throwaway 1 GB database that archives through the same bucket and
credential. If it can back up, the live database can. It does not touch the
live database. On hzprod, use the `-hzprod` directory and `cnpg-backup-s3-key`.

```bash
cd deploy/components
kubectl apply -f postgres-backup-hzdev/externalsecret.yaml -f postgres-backup-hzdev/objectstore.yaml
kubectl -n worklode wait --for=condition=Ready externalsecret/cnpg-backup-gcs-key --timeout=2m
kubectl apply -f postgres-backup/preflight.yaml
kubectl -n worklode wait --for=condition=ContinuousArchiving cluster/worklode-backup-preflight --timeout=5m
kubectl -n worklode wait --for=jsonpath='{.status.phase}'=completed backup/worklode-backup-preflight --timeout=5m
```

**All three `wait` commands must succeed. If one does not, stop here** and read
the reason:

```bash
kubectl -n worklode get cluster worklode-backup-preflight -o jsonpath='{.status.conditions}'
kubectl -n worklode get backup worklode-backup-preflight -o jsonpath='{.status.error}'
```

Then remove the throwaway database, also after a failure:

```bash
kubectl delete -f postgres-backup/preflight.yaml
```

Its few files stay in the bucket, under `worklode-backup-preflight/`. The plugin
never writes into an archive that already has files, so **to run the preflight
again, first change `serverName` in `preflight.yaml`** to a name not used
before, such as `worklode-backup-preflight-2`. Otherwise it fails even when the
credential works.

### 3. Switch it on

In `deploy/overlays/hzdev/kustomization.yaml` (or `hzprod`), uncomment the two
lines under "Database backups", and merge. Flux applies it.

**Worklode is unavailable for about half a minute**, because Postgres restarts
once to load the plugin. The server reconnects by itself.

### 4. Take the first base backup

There is nothing to restore until the first base backup exists, so do not wait
for the night. First wait until archiving works:

```bash
kubectl -n worklode wait --for=condition=ContinuousArchiving cluster/worklode-postgres --timeout=10m
kubectl create -f - <<'EOF'
apiVersion: postgresql.cnpg.io/v1
kind: Backup
metadata: {generateName: worklode-postgres-manual-, namespace: worklode}
spec:
  cluster: {name: worklode-postgres}
  method: plugin
  pluginConfiguration: {name: barman-cloud.cloudnative-pg.io}
EOF
kubectl -n worklode get backup --watch    # until its PHASE is "completed"
```

If the first command times out, archiving does not work and the volume is
filling: see [Archiving fails](#archiving-fails).

### 5. Run the first restore check

```bash
kubectl -n worklode create job --from=cronjob/worklode-restore-check restore-check-first
kubectl -n worklode logs -f job/restore-check-first
```

It ends with `"ok": true`. From here on it runs every night.

### On a first installation

This is the case for hzprod if no Worklode database runs there yet. There is no
data at risk and no restart, so backups can be on from the first day:

1. Fill in the `OWNER-CHOICE` values, and create the namespace
   (`kubectl create namespace worklode`).
2. Do the preflight. It matters here too: with a credential that does not work,
   the new database fills its volume in the same way.
3. Uncomment the two overlay lines before Flux installs Worklode.
4. Take the first base backup and run the first check as above.

If a database does turn out to run there already, follow the full order above.

## Read the nightly result

The result is kept in the ConfigMap `worklode-restore-check`. `lode-server` also
shows it on its admin port, which is reachable only inside the cluster.

The result, the job's log and the metrics give object names, counts and places,
never anything stored in the database, so people who may not read the database
may see them. An error from Postgres is reduced to its code and the server
function that raised it.

```bash
kubectl -n worklode port-forward service/worklode-metrics 9090 &
curl -s localhost:9090/restore-check
```

`last` is the newest run, `lastSuccess` the newest one that passed. The fields
that matter:

| Field | Meaning |
|---|---|
| `ok` | everything matched, nothing in the copy is damaged, and the base backup was at most 26 hours old |
| `error` | why not |
| `mismatches` | each object that differs, with the number of rows on each side; an empty side means missing there. Objects that only the copy has are counted, not named. `damaged:` in `restored` is what the storage check found in the copy |
| `recoverableTime` | the live moment the copy was restored to |
| `archiveDelaySeconds` | how long the WAL of that moment took to reach the bucket: the work a loss would have cost |
| `restoreSeconds` | how long the restore took |
| `backupFinished` | when the base backup was finished |
| `tables`, `rows`, `databaseBytes` | how much was compared |
| `indexes`, `soundnessSeconds` | how many indexes of the copy were checked for damage, and how long the storage check took. Expect about 20 seconds for each GB |

### How the comparison works

The check compares the copy with the live database **at one exact moment**, so
writes going on meanwhile do not disturb it.

1. It waits for an instant with no write in flight, takes a read-only snapshot
   of the live database, and notes the position in the WAL.
2. From that snapshot it records, for every table, the number of rows and a
   checksum over every row; also every sequence (the counter behind new ids)
   and the definition of every column, constraint, index, trigger, view,
   function and extension.
3. It waits until that WAL position is in the bucket, and restores to exactly
   that position.
4. It records the same things from the copy. Any difference fails the check.
5. It checks the copy's storage, as described below. Any damage fails the check.

It reads the live database through a role that can read everything and write
nothing, and refuses to run with any other. Its Kubernetes account can create
and delete one cluster only, `worklode-postgres-restore-check`, and an admission
policy stops that copy from archiving. A damaged backup shows as a failure
after 45 minutes, because the operator retries for that long. If a run is killed, a second job at 07:45
UTC removes the copy.

### How the copy's storage is checked

Equal rows do not prove a sound copy: a damaged index can hide rows that are
there. So the check then reads every page of every table and index in the copy,
Postgres's own catalogs included.

| What | How |
|---|---|
| Tables, with values stored out of line | Postgres's `amcheck` (`verify_heapam`) |
| Ordinary (b-tree) indexes | `amcheck` (`bt_index_parent_check`): the order and links of all pages, each entry found again from the top, every row present in the index, no duplicates in a unique index |
| The text search index (GIN) | the index is asked for every word in the table, and must return exactly the rows that hold it. `amcheck` reads this type only from Postgres 18 on |
| The vector index (HNSW) | no tool for it exists, so the check reads its pages: every page and link is valid, and every row that has a vector is in the index once, with that vector |

An index of another type fails the check until a check for it is written, in
`internal/restorecheck/soundness.go`. A changed link inside the vector index that
still leads to a valid entry is not noticed; it can make a similarity search
slightly less exact.

This needs a superuser, so the copy gets one of its own: the operator makes its
password for the copy, and it disappears with it. **Nothing here runs against the
live database**, and the check's rights there stay read-only.

A damaged table is reported alone, without its indexes. If reading an object
stops the copy's server three times, that object is reported as damaged.

### Limits

Tables marked `UNLOGGED` are never in a backup, so one with rows in it fails the
check. That is intended.

### When it fails

| `error` says | Do |
|---|---|
| `object(s) differ or are damaged` | treat the backups as broken. Look at `mismatches`, take a new base backup, run the check again. If the same object is damaged again, the live database itself is probably damaged there: `REINDEX INDEX CONCURRENTLY` repairs an index; for a table, keep the older backups and get help before changing anything |
| `WAL segment … was not archived` | archiving is stuck, and the volume may be filling: [Archiving fails](#archiving-fails) |
| `could not be recovered`, `did not come up` | the base backup or a WAL file is damaged or missing. Take a new base backup now, then run the check again. To see the reason, apply `deploy/components/postgres-restore/trial.yaml` and read the logs of its `full-recovery` pods; delete the trial afterwards |
| `the run was stopped` | Kubernetes ended the job. Run it again |
| `has no completed backup`, `the newest backup is … old` | look at `kubectl -n worklode get backup` for the reason |
| `no moment without a write in flight` | the database was never quiet for an instant in ten minutes. Run it again at a calmer time |

### Alerts

The server exports these metrics only where backups are on. The first two rules
together cover the promise that no more than a day's work is at risk.

```yaml
groups:
  - name: worklode-backups
    rules:
      - alert: WorklodeWALArchivingFailing
        expr: worklode_wal_last_archive_failure_timestamp_seconds > worklode_wal_last_archived_timestamp_seconds
        for: 15m
        labels: {severity: critical}
        annotations:
          summary: "Worklode's database changes are not reaching the backup bucket, and its volume is filling. See docs/backups.md, Archiving fails."
      - alert: WorklodeNoSuccessfulRestore
        expr: time() - worklode_restore_check_last_success_timestamp_seconds > 26 * 3600
        for: 10m
        labels: {severity: critical}
        annotations:
          summary: "No Worklode backup has been restored and matched in the last 26 hours. See docs/backups.md, When it fails."
      - alert: WorklodeRestoreCheckMetricsMissing
        expr: absent(worklode_restore_check_last_success_timestamp_seconds)
        for: 1h
        labels: {severity: warning}
        annotations:
          summary: "The Worklode server does not report its restore checks, so the two alerts above cannot fire."
```

## Archiving fails

1. See how much room is left, and why it fails:

   ```bash
   kubectl -n worklode exec worklode-postgres-1 -c postgres -- df -h /var/lib/postgresql/data
   kubectl -n worklode get cluster worklode-postgres -o jsonpath='{.status.conditions}'
   ```

2. Fix the credential or the bucket. Postgres then sends everything it kept and
   frees the space by itself. No data is lost and no restart is needed.
3. If that will take longer than the space lasts, comment the two overlay lines
   out again and merge. Postgres restarts once and drops the WAL it kept. **The
   database then has no backup** until you have turned them on again and taken a
   new base backup.

Never delete files in `pg_wal` by hand.

## Restore for real

Use this when the live database is lost, damaged, or holds a mistake too large
to undo. It rebuilds `worklode-postgres` under the same name, so nothing else in
the deployment changes. Everything written after the last archived WAL file, or
after the moment you choose, is gone.

**Do not delete anything before the trial below has worked.**

1. **Stop changes.** This also stops Flux from acting while you work.

   ```bash
   flux suspend kustomization worklode
   kubectl -n worklode scale deployment/worklode --replicas=0
   ```

   If Postgres still runs, send its last changes to the bucket:

   ```bash
   kubectl -n worklode exec worklode-postgres-1 -c postgres -- psql -c 'SELECT pg_switch_wal()'
   ```

2. **Restore a trial copy next to it.** To go back to a moment before a mistake,
   first uncomment `recoveryTarget` in the file and set the time, in UTC.

   ```bash
   kubectl apply -f deploy/components/postgres-restore/trial.yaml
   kubectl -n worklode wait --for=condition=Ready cluster/worklode-postgres-trial --timeout=60m
   kubectl -n worklode exec -it worklode-postgres-trial-1 -c postgres -- psql worklode
   ```

   Look at what you need back, for example
   `SELECT max(received_at) FROM events;`. If it is wrong, delete the trial and
   try another time. If the backup of the current archive cannot be restored at
   all, stop: keep the old volume, it is now the best copy.

3. **Prepare the change in git.** In `deploy/components/postgres-restore/`,
   `cluster-patch.yaml`:
   - set the same `recoveryTarget` as in the trial, or leave it out.
   - check the two `serverName` values. The first is the archive to read, the
     second the new archive to write. They must differ, and the second must
     never have been used.

   In the overlay, add `- ../../components/postgres-restore` below the
   `postgres-backup-…` line. Merge it. Flux is suspended, so nothing happens yet.

4. **Keep the old volume, then remove the old cluster.** The first command makes
   Kubernetes keep the disk after the cluster is gone. Do not skip it.

   ```bash
   PV=$(kubectl -n worklode get pvc worklode-postgres-1 -o jsonpath='{.spec.volumeName}')
   kubectl patch pv "$PV" -p '{"spec":{"persistentVolumeReclaimPolicy":"Retain"}}'
   kubectl get pv "$PV"    # must say Retain
   kubectl -n worklode delete cluster worklode-postgres
   ```

   The number in `worklode-postgres-1` can be higher on an older cluster: use
   the name that `kubectl -n worklode get pvc` shows.

5. **Rebuild.**

   ```bash
   flux resume kustomization worklode
   kubectl -n worklode wait --for=condition=Ready cluster/worklode-postgres --timeout=60m
   ```

   Flux also starts the server again. It restarts a few times until the database
   answers.

6. **Protect the new database at once.** It writes a new, empty archive, so take
   a base backup and run a check, as in "Take the first base backup" and "Run
   the first restore check".

7. **Clean up**, once you are sure: delete the trial
   (`kubectl -n worklode delete cluster worklode-postgres-trial`), and some weeks
   later the old volume and the old archive directory in the bucket. The new
   archive's 30-day clean-up does not touch the old one.

If the whole Kubernetes cluster is lost, install the new one with the
`postgres-restore` line already in the overlay. Only the change in git and the
last two steps apply.

## Change how long backups are kept

Set `retentionPolicy` in the cluster's `objectstore.yaml`, for example `"60d"`,
and merge. No restart is needed. A shorter period deletes older base backups, and
the WAL only they need, after the next backup. Going back to a moment is
possible from the oldest base backup that is kept.

Times of day are in `scheduled-backup.yaml` (six fields, seconds first) and
`restore-check.yaml` (five fields), both UTC. Keep the check at least an hour
after the backup.
