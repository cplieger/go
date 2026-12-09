# Rotating and retiring keys

This page covers how an app's key file gets a new key and loses its old one: the two verbs, what each does and refuses, the copies they keep, and what a holder's re-seal hook must do. It is for the person who runs the app and for the developer who wires the verbs into it. The key file itself is in [The key file](key-file.md), and its backups in [Durability and backups](durability.md).

## The two verbs

A key file changes keys only through these two verbs:

- **`rotate-key`**, the host command `RunRotateKey` runs, with the app stopped. It makes a new current key, keeps the old one as the previous key, and seals every holder's stored values again under the new key. It never retires the previous key. In an app built on bolttable it is `store rotate-key`.
- **`admin retire-key`**, the running app's admin verb, which calls `RetireKey`. It removes the previous key once nothing needs it, and refuses until then.

Run `rotate-key` only from the host command that holds the app's store leases, never in the running app: it does not rebuild what the running app holds on a `Subkey`.

## The order of a rotation

1. Stop the app.
2. Run `rotate-key`. It answers 0 once the rotation is complete, and prints the time it rotated. Any other answer says what to do, and running it again resumes where it stopped.
3. Start the app.
4. Wait until the key file's longest ttl has passed since the printed time, as [The longest ttl](#the-longest-ttl) says.
5. Run `admin retire-key`.
6. Keep an off-host copy of each new copy in the rotation directory, as [The rotation directory](#the-rotation-directory) says.

Run one key change at a time. `rotate-key` refuses to start while the last retire's copy is missing, and `admin retire-key` refuses until a rotation is complete.

An unexpired session, sign-in cookie or other expiring value never stops `rotate-key`. `Open` does not return a value's expiry, so sealing an expiring value again would give it a new life. Such values are not sealed again: they expire during step 4's wait.

## The longest ttl

The retire's wait covers every value sealed under the bound the rotation recorded or the running key file's own, and the key file's `Sealer` enforces that bound at `Seal`. A value sealed under a larger bound that was lowered at or before the rotation is the operator's to wait out, as below. Open the key file with `OpenKeyFile(ctx, path, sealed.WithLongestTTL(d))`, where `d` is the longest ttl any code passes to `Seal` on the key file's `Sealer`: the app's own sessions and flows, and every library the app hands that `Sealer` to. A value on a `Sealer` built from a `Subkey`, such as httpwire's page cursors, is not counted. The host command that runs `rotate-key` and the running app pass the same `d`, from the app's configuration. `KeyFile.LongestTTL` reads it back, so the program that composes both can compare them.

- The key file's `Sealer` refuses a `Seal` whose ttl is over `d` with `ErrLongTTL`. A key file opened with no bound, or with one under a second, refuses every `Seal`. `SealAtRest` takes no bound. A missed issuer therefore fails at its first `Seal`, in the app's tests, instead of outliving the retire.
- `rotate-key` records the offline key file's `d` in the rotation record, in whole seconds rounded up, when the record first names the new key.
- `admin retire-key` waits until the rotation time plus the larger of the recorded bound and the running key file's own. A bound lowered after the rotation cannot shorten the wait.
- Values sealed before a bound was lowered keep their ttl. After lowering it, run the app on the new bound for the old bound's length before the next `rotate-key`, which records the new one.
- Put a value a client holds for long, such as a trusted-device cookie, on a `Sealer` built with `New` from a `Subkey`, which takes no bound. A rotation changes that subkey, so such values stop opening at the app's start after `rotate-key`.

## What rotate-key does in each case

`rotate-key` reads the key file's key ids, written `{C, P}` below with `P` absent while it holds one key, and the rotation record. The first row that matches runs.

| # | Key ids | Record | What it does | Exit |
| --- | --- | --- | --- | --- |
| 1 | no key | any | refuses `ErrNoKey`: the app's first start creates the key | 1 |
| 2 | `{C}` | absent, or `done` with new `C` | a fresh rotation: the pre-check, the copy `before-C` (an existing one holding `C` alone is reused, one holding other ids refuses with exit 4), the record `rotating`, the rotation to a new key `N`, the record's new id, time and bound, the copy `after-N`, the re-seal, the completion check and the record `resealed` | 0 |
| 3 | `{C}` | `rotating`, old `C`, no new id | the rotation never landed: as row 2 | 0 |
| 4 | `{N, C}` | `rotating`, old `C` | resumed after the rotation: records `N`, the time and the bound where absent, takes `after-N` where absent, then the pre-check, the re-seal, the completion check and the record `resealed` | 0 |
| 5 | `{N, C}` | `resealed`, old `C`, new `N`, `after-N` present | checks again: the pre-check, every hook's re-seal and the completion check, so a value a hook missed is sealed again here, and prints the rotation time again | 0 |
| 6 | `{N, C}` | `resealed`, old `C`, new `N`, `after-N` missing | takes `after-N` again, checked, prints the rotation time again and stops | 0 |
| 7 | `{N}` | `resealed` or `retired`, new `N`, `retired-N` missing | refuses `ErrRetireUnfinished`: a retire landed and its copy is missing | 1 |
| 8 | `{N}` | `resealed` or `retired`, new `N`, `retired-N` present | the last rotation is finished: as row 2 | 0 |
| 9 | `{N, C}` | absent, or `done` with new `C` | a rotation outside these verbs, such as a sealed v1 build's: adopted from `before-C` holding `C` alone, or from `retired-C`, copied to `before-C` first, then as row 4. With neither it refuses `ErrRotationUnknown` | 0, or 1 |
| 10 | anything else | anything else | refuses `ErrRotationUnknown`: the key file changed outside these verbs, or the record does not decode | 1 |

Every run after the rotation landed uses `before-C`, read without being written, as the key file before the rotation: a hook gets it as `ResealInput.Before`. A missing `before-C`, or one holding other ids, stops the run with exit 5 and `ErrCopyMismatch`. Put back its off-host copy and run `rotate-key` again. The live key file is never rolled back to it.

An adopted rotation records the run's own time as its rotation time, later than the real one, so the retire's wait only gets longer, and the run's own bound.

## Exit codes

| Exit | Meaning |
| --- | --- |
| 0 | done: the rotation is complete and durable, or the missing copy was taken |
| 1 | refused, nothing changed: no key, an unfinished retire, a key file changed outside these verbs, values that open under no key found before the rotation, or a key file or key directory the module refuses |
| 2 | usage: an argument, or a wiring fault of the program that mounts the command. Nothing is touched |
| 4 | a check failed before the rotation, nothing changed in the key file: a copy that does not hold the key ids it should, or a hook's fault in the pre-check |
| 5 | did not finish: an I/O failure, a write not reported durable, a hook's fault, values that open under no key found after the rotation, the completion check, a copy check after the rotation, or a signal. Run `rotate-key` again to resume |

Exit 3, locked, belongs to a host command that answers it before `rotate-key` runs, such as bolttable's store command when the app still holds its store. "Nothing changed" counts the key file and the stores: a copy or record written before a refusal is progress, and the next run reuses it.

## What it prints

stdout holds one line per step: the case it took (`case: fresh`, `case: Rotate never landed`, `case: resumed after Rotate`, `case: check again`, `case: copy taken` or `case: rotated outside rotate-key, adopted`), each copy's name in the rotation directory with the key ids it holds, each hook's name with how many values it sealed again, and on exit 0 the line `rotated at <time>; retire after this plus the larger of the recorded and live ttl bounds`: the recorded bound is the record's `ttl`, and the live one is the `WithLongestTTL` of the key file `admin retire-key` opens.

stderr holds a refusal: a first line `rotate-key: <name>` with the error's name, a line per fact the command computed (key ids, hook names, counts, a value's reference, a copy's name), then a last line `fix: <fix>` with the fix below. Neither stream holds a key, a sealed value, a value's plaintext, the key file's path or an error's own text, which can carry the path or a holder's detail. A reference is printed in Go's quoted form, with every byte outside printable ASCII escaped. Neither verb writes a log line: `rotate-key` reports on its two streams, and `RetireKey` returns its report or refusal to the admin verb that calls it, which logs it.

| Error | Fix |
| --- | --- |
| `ErrMisuse` | run rotate-key with no argument. A wiring fault above is the mounting program's to fix |
| `ErrNoKey` | nothing to rotate: the app's first start creates the key |
| `ErrUnopenable` | start the app, clear each value named above, stop the app and run rotate-key again |
| `ErrRetireUnfinished` | run the app's admin retire-key again, which takes the missing copy |
| `ErrRotationUnknown` | the key file changed outside rotate-key and admin retire-key: docs/rotation.md says how to decide which key file is right |
| `ErrCopyMismatch` | put back the copy named above from its off-host copy, or move aside one that holds other key IDs, then run rotate-key again |
| `ErrResealIncomplete` | fix each holder named above, then run rotate-key again, which resumes |
| `hook failed` | fix the hook named above, then run rotate-key again, which resumes |
| `ErrNotDurable` | fix the disk, then run rotate-key again, which resumes |
| `ErrKeyFileChanged` | decide which key file is right and restore it with the app stopped (docs/durability.md), then run rotate-key again |
| `ErrUnsafeKeyFile` | make the key directory, the key file, the rotation directory and its files the app user's own and private, then run rotate-key again |
| `ErrKeyFileFormat` | restore the key file from its copy with the app stopped (docs/durability.md) |
| `stopped` | run rotate-key again, which resumes where it stopped |
| `I/O error` | run rotate-key again, which resumes where it stopped |

`I/O error` is followed by the system's error text, such as `input/output error`, when it has one. `ErrUnopenable` names each value that opens under no key the file holds, by the reference its hook gives, such as a settings path or a user id. Clearing it is the app's own step: the admin channel's reset for a second factor, and clearing that path for a settings secret.

### Deciding which key file is right

`ErrRotationUnknown` means the key file and the record disagree, and sealed does not guess, since a wrong guess rolls back the keys a store is sealed under. The rotation directory names every copy by the key id it holds. With the app stopped:

1. With the key file holding two keys and no record, a rotation outside these verbs left it: place the copy taken before that rotation, which holds the old key alone, at `before-<old id>`, moving aside any other file there first, and run `rotate-key` again.
2. Otherwise, decide from the copies and the app's data backups which key file the stores are sealed under. Restore that one as [Backup and restore](durability.md#backup-and-restore) says, move the record aside, and run `rotate-key` again.

## The rotation directory

The verbs keep their progress and their copies in the key file's path with `.rotation` added, inside the key directory: for `/keys/sealed.key`, `/keys/sealed.key.rotation/`. It is made at 0700 on first use and refused (`ErrUnsafeKeyFile`) when it is a symlink, not a directory, another user's or open to group or other. Its files are 0600, written whole and synced before the next step. Their format is in [Key file and sealed value formats](format.md#the-rotation-directory). Its copies hold usable keys: keep the directory out of served roots and data backups, as [Backup and restore](durability.md#backup-and-restore) says.

| Name | Written by | Holds | Needed for |
| --- | --- | --- | --- |
| `record` | both verbs | the rotation's state | resuming, and the retire's check |
| `before-<old id>` | `rotate-key`, before the rotation | the old key alone | resuming, the retire's counts, and restoring a data backup taken before the rotation |
| `after-<new id>` | `rotate-key`, after the rotation | both keys | the retire's check, and restoring a data backup taken between the rotation and the retire |
| `retired-<new id>` | `admin retire-key`, after the retire | the new key alone | the next change, and restoring a data backup taken after the retire |

A copy is written only where nothing is, then read back and checked byte for byte against the key file and against the key ids it should hold. No copy is ever written over or installed as the key file. A copy that is missing, differs or holds other ids is `ErrCopyMismatch`.

The copies stay until you remove them: sealed cannot see which backups still need which key. That has a cost. The directory keeps every old key beside the current one, so anyone who can read the key mount can also open the older data backups. So:

- **Keep an off-host copy of each copy beside the data backups it opens.** A lost key mount then does not lose the key an older backup needs.
- Keep each copy where only the people who may read every sealed value can reach it, apart from the data's own backup.
- To narrow the exposure, remove a copy here once its off-host copy is made and the retire is done.

## The re-seal hook

Each holder of the key file, a store or file whose values are sealed under it, gives `rotate-key` a `ResealHook` under its holder name: 1 to 257 bytes of a-z, 0-9 and `._/-`. The same name keys its count for `admin retire-key`. Both verbs take at most 4,096 holders.

- `Pending` counts the holder's values that need the previous key (`Stale`) and names those that open under no key (`Unopenable`). It writes nothing. `Reseal` seals each stale value again under its own purpose and answers how many. A second call answers 0. Both run in name order, `Pending` before and after `Reseal`.
- Both see only values sealed with `SealAtRest`. An expiring value is never counted, sealed again or named.
- Each call judges against the key file as it stands at that call. A holder whose store keeps per-open state opens the store inside each call, so a hook built before the rotation still counts what the rotation made stale.
- A holder on the key file's own `Sealer` judges a value with `ResealInput.Sealer`: current true is current, current false is stale, and no open is unopenable. A holder on a `Subkey` takes the old subkey from `ResealInput.Before` and the new one from `ResealInput.Sealer`: a value that opens under the new subkey is current, one that opens only under the old is stale, and one that opens under neither is unopenable.
- A reference names a value the operator can clear, such as a settings path, a user id or a record id: never a value, a URL or stored bytes.
- A holder that stores a `MAC` tag makes it again in `Reseal`.
- A hook seals and writes only its own holder's values.

## Retiring the previous key

`admin retire-key` calls `RetireKey` with the app's key file, opened with its `WithLongestTTL`, and every holder's count under its holder name. It writes nothing until every condition holds:

1. A retire already landed: it checks that a present `retired-<new id>` holds the new key alone, or takes a missing one, then marks the record done. A finished retire is left as it is.
2. The key file holds a previous key.
3. The record shows a completed rotation of exactly these two keys.
4. `after-<new id>` is present, matches the key file and holds both ids, and a present `retired-<new id>` holds the new key alone.
5. The larger of the bound the rotation recorded and the key file's own has passed since the recorded rotation time.
6. Every holder's count, judged with `before-<old id>` as `ResealInput.Before`, is zero, and the counts' holder names are exactly the record's hook names.

Then it removes the previous key from the key file, from the `Sealer` the app already holds at once, and takes `retired-<new id>`, checked to hold the new key alone. A call stopped after the key file changed finishes on the next call. While the running app still holds both keys, because the key file's write landed and was not reported durable, the next call finishes that write without checking conditions 4 to 6 again: the key file already holds the new key alone, so `after-<new id>` no longer matches it. After a restart the key file holds the new key alone, and condition 1 applies.

A refusal is a `*RetireRefusalError` carrying facts, never prose: its code, the key ids, the copy that failed its check, the time the wait ends and each holder's count. `key_copy_mismatch` has one fix per copy, so its `Copy` picks the row.

| Code | Copy | Error | Fix |
| --- | --- | --- | --- |
| `key_no_rotation` | | `ErrNoRotation` | run rotate-key with the app stopped first |
| `key_rotation_incomplete` | | `ErrRotationIncomplete` | run rotate-key with the app stopped. It resumes, or names the record or copy to fix |
| `key_copy_mismatch` | `after` | `ErrCopyMismatch` | move aside a present `after-<new id>`, then run rotate-key with the app stopped, which takes it again |
| `key_copy_mismatch` | `before` | `ErrCopyMismatch` | move aside a present `before-<old id>`, put back its protected off-host copy, then run admin retire-key again. rotate-key cannot take it again, since the key file no longer holds the old key alone |
| `key_copy_mismatch` | `retired` | `ErrCopyMismatch` | move aside the present `retired-<new id>`, then run admin retire-key again, which takes it again |
| `key_retire_wait` | | `ErrRetireWait` | run admin retire-key again once the time the refusal carries has passed |
| `key_values_pending` | | `ErrValuesPending` | stop the app and run rotate-key again, which seals the named holders' values again. A holder counted -1 or listed with no hook is wired under another name in one of the two maps |

### Why the retire needs no restart

`RetireKey` rebuilds nothing that holds a `Subkey`, and that is safe for one reason: a `Subkey` derives only from the current key, and `rotate-key` runs with the app stopped. The app's start after the rotation took every `Subkey` from the new key, so no holder in the running app has the previous one, and the retire removes only the previous key. Stored values sit on the key file's own `Sealer`, which the retire updates in place. No exported call rotates a key in a running process, so this holds for every app.

## After a leaked key

A rotation does not hide a value that was already exposed: whoever read the old key can still open every value sealed under it, in the store and in every backup. After a leaked key, rotate and retire as above, and also replace each secret at its source: re-enrol every authenticator, revoke and reissue every forge or API token, and change every password a sealed value held.
