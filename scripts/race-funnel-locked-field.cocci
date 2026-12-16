// Stage 1 of the race-candidate funnel (#397): a struct-member access
// made between a lock and its matching unlock. Prints
// "LOCKED file:line field=name". Joined against unguarded-write.cocci's
// output by scripts/race-funnel.sh to find "stored unlocked in one
// place, accessed locked in another" candidates.

@r_mutex@
expression E, X;
identifier fld;
position p;
@@
mutex_lock(E);
<...
X->fld@p
...>
mutex_unlock(E);

@script:ocaml@
p << r_mutex.p;
fld << r_mutex.fld;
@@
Printf.printf "LOCKED %s:%s field=%s\n" (List.hd p).file (string_of_int (List.hd p).line) fld

@r_spin@
expression E, X;
identifier fld;
position p;
@@
spin_lock(E);
<...
X->fld@p
...>
spin_unlock(E);

@script:ocaml@
p << r_spin.p;
fld << r_spin.fld;
@@
Printf.printf "LOCKED %s:%s field=%s\n" (List.hd p).file (string_of_int (List.hd p).line) fld

@r_spin_irqsave@
expression E, X, F;
identifier fld;
position p;
@@
spin_lock_irqsave(E, F);
<...
X->fld@p
...>
spin_unlock_irqrestore(E, F);

@script:ocaml@
p << r_spin_irqsave.p;
fld << r_spin_irqsave.fld;
@@
Printf.printf "LOCKED %s:%s field=%s\n" (List.hd p).file (string_of_int (List.hd p).line) fld

@r_spin_irq@
expression E, X;
identifier fld;
position p;
@@
spin_lock_irq(E);
<...
X->fld@p
...>
spin_unlock_irq(E);

@script:ocaml@
p << r_spin_irq.p;
fld << r_spin_irq.fld;
@@
Printf.printf "LOCKED %s:%s field=%s\n" (List.hd p).file (string_of_int (List.hd p).line) fld

@r_spin_bh@
expression E, X;
identifier fld;
position p;
@@
spin_lock_bh(E);
<...
X->fld@p
...>
spin_unlock_bh(E);

@script:ocaml@
p << r_spin_bh.p;
fld << r_spin_bh.fld;
@@
Printf.printf "LOCKED %s:%s field=%s\n" (List.hd p).file (string_of_int (List.hd p).line) fld

@r_raw_spin@
expression E, X;
identifier fld;
position p;
@@
raw_spin_lock(E);
<...
X->fld@p
...>
raw_spin_unlock(E);

@script:ocaml@
p << r_raw_spin.p;
fld << r_raw_spin.fld;
@@
Printf.printf "LOCKED %s:%s field=%s\n" (List.hd p).file (string_of_int (List.hd p).line) fld

@r_raw_spin_irqsave@
expression E, X, F;
identifier fld;
position p;
@@
raw_spin_lock_irqsave(E, F);
<...
X->fld@p
...>
raw_spin_unlock_irqrestore(E, F);

@script:ocaml@
p << r_raw_spin_irqsave.p;
fld << r_raw_spin_irqsave.fld;
@@
Printf.printf "LOCKED %s:%s field=%s\n" (List.hd p).file (string_of_int (List.hd p).line) fld
