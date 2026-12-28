# Retest: known defects through the model search

*2026-11-30. Tool: the frozen build of Nov 26, then `main` with #353 and
#356.*

## Question

Five defects in widely used Go parsers had been found earlier by manual
differential testing (one implementation against others), outside
countersign's pipeline. Would countersign find them, given a spec written from the
documented contract? This is the first level of the retest: the spec is
given, the tool searches. Two of the defects are public or harmless to
name here (miekg/dns, `x/net/http2/hpack`); three are unreported, so this
page counts them and names only the model gaps they exposed.

Each spec ran with `countersign run -specs-only` (model search and replay)
and `countersign fuzz -fuzztime 60s`.

## Result

| defect | model search, Nov 26 build | after #353 and #356 | `countersign fuzz` |
|---|---|---|---|
| miekg/dns: `Msg.Len` against `len(Msg.Pack())` on typed records; an SOA with empty RDATA does not survive Unpack → Pack → Unpack | held all three specs | two of three found at trials 0 and 319, confirmed | violated all three, one only on an older known defect |
| `x/net/http2/hpack`: two dynamic table size updates between header blocks | found at trial 164, confirmed | the same | found after 53 s, 1.45M executions |
| unreported A (a DNS parser) | found at trial 50, confirmed | the same | violated at a seed |
| unreported B (an ASN.1 parser) | held, every trial vacuous | found at trial 0, confirmed | violated at a seed |
| unreported C (an ASN.1 parser) | found at trial 5, but only on havoc results | found at trial 4 on the translated parser, confirmed | violated at a seed |

Before the fixes the model found two of five on its own merit; after
them, all five. `countersign fuzz` violated all five specs, four at or near a
seed, so it was not the engine that needed the fixes; the model was.

The hpack spec needed one repair: its first version changed the table
size in the middle of a header block, which the encoder's documentation
rules out ("the next WriteField will emit" the update), and the model's
first counterexample was that misuse. With the size changed only between
blocks, it found the defect.

## Gaps the retest exposed

- #353: miekg/dns builds each record through a constructor in a
  package-level map of function literals (`TypeToRR`). The literals were
  not translated, and `dns.RR` has more boxed implementers (some 90) than
  the dispatch bound (64), so the typed-record layer was havoc. Fixed: the
  initializer's function literals are translated with it, and the bound
  is 256.
- #356: `encoding/asn1.Unmarshal` decodes through `reflect`, so ASN.1
  parsers' specs held vacuously; `crypto/x509` was not translated because
  it imports `net`, `os` and `unsafe`. Fixed: the frontend generates a
  decoder per static type from encoding/asn1's own `parseField`, checked
  against Go by `TestASN1Model`; `crypto/x509` and `cryptobyte` are
  translated; `time.Parse` is translated, since asn1's times round-trip
  through it.
- #354: the exhaustive engine skipped a spec whose 13-way selector input
  sat next to a byte slice. Fixed: over the limit it enumerates prefixes
  of each input, small values first, and a counterexample held for the
  end is reported when the budget stops the run.
- #355: `countersign fuzz` stops each spec at its first failure, so one spec
  reported an older defect instead of the one sought. Fixed: it goes on
  after a failure and reports one input per failure class.
- A spec that is vacuous on every trial is reported as "no spec violated"
  (comment on #339), and a counterexample resting only on havoc is shown
  as an ordinary confirmed finding (comment on #84).

## Level B: the agent writes the specs (2026-12-01)

The second level removes the hand-written specs and gives `countersign agent`
only the package (`-llm claude-code`, no guidance). The question is whether
the agent writes, blind, an oracle of the right class for each known
defect. (The two public targets are named; the three unreported ones stay
A, B and C, as above, and are described only by the oracle class, not the
defect.)

**It writes an oracle of the right class on four of the five targets:**

- **miekg/dns:** `SeqMsgLenMatchesPack` (`Len` == `len(Pack)`) and
  `SeqMsgPackUnpackRoundTrip` — the Level A oracle exactly.
- **hpack:** `SeqSizeUpdateSignalsMinimum` (the dynamic-table-size-update
  property) and `SeqEncodeDecodeRoundTrip`.
- **A (a DNS parser):** a decode→re-encode round trip and a
  decode-agrees-with-skip differential — the class the Level A spec used.
- **B (an ASN.1 parser):** a parse round trip and a field-consistency
  spec of the right class.
- **C (an ASN.1 parser):** only structural invariants of the parser
  (lengths, no trailing data, determinism), **not** the specific rule the
  defect breaks. The one miss: good general oracles, not the one needed.

**End to end, the blind run confirms the defect only on the smaller
packages.** miekg/dns and hpack (and A) both wrote *and* reached their
oracle: the search flagged the agent's round-trip / size-update specs. On
the larger packages (B, with the generated `encoding/asn1` decoders of
#356 as extra functions; and the record-per-type packages) the agent's
semantic specs were crowded out — `countersign agent` searches the `no_panic`
template of every function alongside the agent's specs, and the templates
filled the time budget before the round-trip and consistency specs were
reached. The written specs are right; the run did not get to them.

That is a countersign issue, not an agent one: on a large package a blind run
should search the agent's own specs first, or `-run`-filter to them,
rather than let the per-function `no_panic` templates crowd them out
(#361).

## Conclusion

Level A (spec given): the model search finds all five defects once #353,
#354, #355 and #356 are in; before them it found two. Level B (agent
blind): the agent writes an oracle of the right class on four of five
targets (C is the miss), and on the smaller packages the blind run
reaches that oracle; on the larger ones the written specs are not reached
within the run's budget (#361).
