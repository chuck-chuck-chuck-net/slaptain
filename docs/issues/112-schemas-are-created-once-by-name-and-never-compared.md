---
id: 112
title: "A SlapdSchema is created once by name and never compared again"
state: open
labels: [kind::bug, area::operator]
created: 2026-12-13
source: "checking ADR-006's decision block against the code, 2026-12-13"
---

# #112 A SlapdSchema is created once by name and never compared again

ADR-006 decides an additive, desired-minimum lifecycle: the schema controller
adds the elements a `SlapdSchema` declares, never deletes or modifies one, and
reports an element that exists with a different definition as `SchemaDrift`.

The controller does less (read from the code, not run): `applySchemaToPod`
(`slapdschema_controller.go`) lists the schema entries under `cn=schema,cn=config`
by name and, if one with this schema's name exists, logs "schema sub-entry
already exists" and returns. Nothing is compared. `SchemaDrift` appears nowhere
in the operator, only in ADR-006.

So:

- an attribute type or object class **added** to an existing `SlapdSchema`
  never reaches any pod that already has the schema, and nothing says so;
- a schema whose definition **differs** on a pod (a hand edit, an older
  version of the CR) is not reported;
- a pod that gets the schema later (a new replica) gets the CR's current
  definition while older pods keep the old one, so pods can hold different
  definitions under one name, silently.

Which of these matters in practice is unmeasured; the first is the likely one,
because extending a schema is ordinary maintenance.

Done when: the controller compares the declared elements with the pod's,
adds the missing ones (ADR-006's additive rule), reports a differing definition
as a condition naming the pod and the element, and an e2e adds an attribute
type to a live schema and sees it on every pod, red first against today's code.
ADR-006's Status says "partly built" until then.
