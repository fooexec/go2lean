// Stage 1 of the race-candidate funnel (#397): a struct-member store that
// is not covered by the lock the function just released -- direct,
// if-guarded, or if-block-guarded. Prints "WRITE file:line field=name".
// High recall, high false-positive rate by design: scripts/race-funnel.sh
// joins this against locked-field.cocci's output to cut the noise.

@r_mutex@
expression E, X;
identifier fld;
position p;
@@
mutex_unlock(E);
...
(
X->fld@p = ...;
|
if (...)
X->fld@p = ...;
|
if (...) { ... X->fld@p = ...; ... }
)

@r_spin@
expression E, X;
identifier fld;
position p;
@@
spin_unlock(E);
...
(
X->fld@p = ...;
|
if (...)
X->fld@p = ...;
|
if (...) { ... X->fld@p = ...; ... }
)

@r_spin_irqrestore@
expression E, F, X;
identifier fld;
position p;
@@
spin_unlock_irqrestore(E, F);
...
(
X->fld@p = ...;
|
if (...)
X->fld@p = ...;
|
if (...) { ... X->fld@p = ...; ... }
)

@r_spin_irq@
expression E, X;
identifier fld;
position p;
@@
spin_unlock_irq(E);
...
(
X->fld@p = ...;
|
if (...)
X->fld@p = ...;
|
if (...) { ... X->fld@p = ...; ... }
)

@r_spin_bh@
expression E, X;
identifier fld;
position p;
@@
spin_unlock_bh(E);
...
(
X->fld@p = ...;
|
if (...)
X->fld@p = ...;
|
if (...) { ... X->fld@p = ...; ... }
)

@r_raw_spin@
expression E, X;
identifier fld;
position p;
@@
raw_spin_unlock(E);
...
(
X->fld@p = ...;
|
if (...)
X->fld@p = ...;
|
if (...) { ... X->fld@p = ...; ... }
)

@r_raw_spin_irqrestore@
expression E, F, X;
identifier fld;
position p;
@@
raw_spin_unlock_irqrestore(E, F);
...
(
X->fld@p = ...;
|
if (...)
X->fld@p = ...;
|
if (...) { ... X->fld@p = ...; ... }
)

@script:ocaml@
p0 << r_mutex.p; fld0 << r_mutex.fld;
@@
Printf.printf "WRITE %s:%s field=%s\n" (List.hd p0).file (string_of_int (List.hd p0).line) fld0

@script:ocaml@
p1 << r_spin.p; fld1 << r_spin.fld;
@@
Printf.printf "WRITE %s:%s field=%s\n" (List.hd p1).file (string_of_int (List.hd p1).line) fld1

@script:ocaml@
p2 << r_spin_irqrestore.p; fld2 << r_spin_irqrestore.fld;
@@
Printf.printf "WRITE %s:%s field=%s\n" (List.hd p2).file (string_of_int (List.hd p2).line) fld2

@script:ocaml@
p3 << r_spin_irq.p; fld3 << r_spin_irq.fld;
@@
Printf.printf "WRITE %s:%s field=%s\n" (List.hd p3).file (string_of_int (List.hd p3).line) fld3

@script:ocaml@
p4 << r_spin_bh.p; fld4 << r_spin_bh.fld;
@@
Printf.printf "WRITE %s:%s field=%s\n" (List.hd p4).file (string_of_int (List.hd p4).line) fld4

@script:ocaml@
p5 << r_raw_spin.p; fld5 << r_raw_spin.fld;
@@
Printf.printf "WRITE %s:%s field=%s\n" (List.hd p5).file (string_of_int (List.hd p5).line) fld5

@script:ocaml@
p6 << r_raw_spin_irqrestore.p; fld6 << r_raw_spin_irqrestore.fld;
@@
Printf.printf "WRITE %s:%s field=%s\n" (List.hd p6).file (string_of_int (List.hd p6).line) fld6
