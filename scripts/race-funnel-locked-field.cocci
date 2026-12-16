// Stage 1 of the race-candidate funnel (#397): a struct-member access
// between a lock and its matching unlock. Prints "LOCKRANGE
// file:lockline:unlockline" for each lock/unlock pair and "FIELD
// file:line field=name" for every struct-member access; joined by
// scripts/race-funnel.sh (a FIELD line between some LOCKRANGE's two
// lines, same file, stands in for "locked") and then against
// unguarded-write.cocci's WRITE lines to find "stored unlocked in one
// place, accessed locked in another" candidates.
//
// Not "LOCKED file:line field=name" straight from a single combined
// "lock(E); <... X->fld@p ...> unlock(E);" pattern, as this used to be:
// <... ...> searches for X->fld anywhere, at any nesting depth, as many
// times as it occurs, with E unconstrained -- on lock-heavy files with
// many fields in between (net/netfilter's, which this exact shape hit),
// that backtracking search dominates spatch's time, 30s+ on single
// files such as net/bluetooth/l2cap_core.c or net/smc/af_smc.c against
// a file-wide median of ~0.2s. The two patterns below are each a flat,
// single-candidate match with no span search inside it -- the same
// shape unguarded-write.cocci already uses fast -- so the cost that
// used to be spatch's is now two cheap linear scans plus a line-range
// join scripts/race-funnel.sh already does in the shell.

@r_mutex@
expression E;
position p1, p2;
@@
mutex_lock@p1(E);
...
mutex_unlock@p2(E);

@script:ocaml@
p1 << r_mutex.p1; p2 << r_mutex.p2;
@@
Printf.printf "LOCKRANGE %s:%s:%s\n" (List.hd p1).file (string_of_int (List.hd p1).line) (string_of_int (List.hd p2).line)

@r_spin@
expression E;
position p1, p2;
@@
spin_lock@p1(E);
...
spin_unlock@p2(E);

@script:ocaml@
p1 << r_spin.p1; p2 << r_spin.p2;
@@
Printf.printf "LOCKRANGE %s:%s:%s\n" (List.hd p1).file (string_of_int (List.hd p1).line) (string_of_int (List.hd p2).line)

@r_spin_irqsave@
expression E, F;
position p1, p2;
@@
spin_lock_irqsave@p1(E, F);
...
spin_unlock_irqrestore@p2(E, F);

@script:ocaml@
p1 << r_spin_irqsave.p1; p2 << r_spin_irqsave.p2;
@@
Printf.printf "LOCKRANGE %s:%s:%s\n" (List.hd p1).file (string_of_int (List.hd p1).line) (string_of_int (List.hd p2).line)

@r_spin_irq@
expression E;
position p1, p2;
@@
spin_lock_irq@p1(E);
...
spin_unlock_irq@p2(E);

@script:ocaml@
p1 << r_spin_irq.p1; p2 << r_spin_irq.p2;
@@
Printf.printf "LOCKRANGE %s:%s:%s\n" (List.hd p1).file (string_of_int (List.hd p1).line) (string_of_int (List.hd p2).line)

@r_spin_bh@
expression E;
position p1, p2;
@@
spin_lock_bh@p1(E);
...
spin_unlock_bh@p2(E);

@script:ocaml@
p1 << r_spin_bh.p1; p2 << r_spin_bh.p2;
@@
Printf.printf "LOCKRANGE %s:%s:%s\n" (List.hd p1).file (string_of_int (List.hd p1).line) (string_of_int (List.hd p2).line)

@r_raw_spin@
expression E;
position p1, p2;
@@
raw_spin_lock@p1(E);
...
raw_spin_unlock@p2(E);

@script:ocaml@
p1 << r_raw_spin.p1; p2 << r_raw_spin.p2;
@@
Printf.printf "LOCKRANGE %s:%s:%s\n" (List.hd p1).file (string_of_int (List.hd p1).line) (string_of_int (List.hd p2).line)

@r_raw_spin_irqsave@
expression E, F;
position p1, p2;
@@
raw_spin_lock_irqsave@p1(E, F);
...
raw_spin_unlock_irqrestore@p2(E, F);

@script:ocaml@
p1 << r_raw_spin_irqsave.p1; p2 << r_raw_spin_irqsave.p2;
@@
Printf.printf "LOCKRANGE %s:%s:%s\n" (List.hd p1).file (string_of_int (List.hd p1).line) (string_of_int (List.hd p2).line)

@r_field@
expression X;
identifier fld;
position p;
@@
X->fld@p

@script:ocaml@
p << r_field.p; fld << r_field.fld;
@@
Printf.printf "FIELD %s:%s field=%s\n" (List.hd p).file (string_of_int (List.hd p).line) fld
