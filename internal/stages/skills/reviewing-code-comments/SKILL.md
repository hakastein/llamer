---
name: reviewing-code-comments
description: Use when reviewing comments and docblocks in a diff, a branch or a merge request
---

# Reviewing code comments

## Overview

By default a comment is not needed. If in doubt, it is a finding.

There are two exceptions:

- the comment explains what the code and the names do not show;
- the docblock describes a public API.

## A Comment in the Code

It is needed if it explains:

- why it is done this way and not the obvious way;
- a hidden side effect of a call;
- a quirk of an external system or data that the code is written around;
- a non-obvious algorithm.

Its length is 1–3 lines.

Bad, restates the condition:

```
// Check the URL
if url == "" || url.startsWith("$") {
    return null
}
```

Good, explains where the `$` in the URL comes from:

```
// The runner substitutes an unset variable with its own name and a dollar sign,
// not with an empty string.
if url == "" || url.startsWith("$") {
    return null
}
```

## A Public API Docblock

A public API is the exported functions and classes of a library, an SDK or a
module, and the endpoints of a service. `public` methods called only inside the
module follow the rules for a comment in the code.

The benchmark is a standard library or a good SDK: the method can be called
correctly from its docblock, without reading the implementation. The first line
says what the method does. Then comes what the signature does not say, even if
the body shows it:

- units of measurement and allowed values;
- edge cases;
- errors and how to handle them;
- idempotency and thread safety;
- who closes the resource;
- an example, if the call is not obvious.

There is no line limit.

Bad, repeats the signature:

```
// Performs a charge.
//
// order — the order
// amount — the amount
// key — the key
// Returns a payment.
public charge(order, amount, key) -> Payment
```

Good:

```
// Charges the card linked to the order and returns the completed payment.
//
// amount — in minor units of the order currency: 1050 is 10.50.
//
// key — idempotency key: a repeat with the same key within 24 hours returns
// the first payment.
//
// Errors:
//   CardDeclined — the bank refused, another card is needed.
//   Timeout — the outcome is unknown, repeat the call with the same key.
//
// Example:
//   payment = charge(order, 1050, key: order.id)
public charge(order, amount, key) -> Payment
```

Rewrite a bad public API docblock instead of deleting it. Take the facts from the
code.

## Common Mistakes

- restating the code: "Return the result" above a `return`, "Iterate over the
  items" above a loop;
- an empty heading: repeats the function signature or the variable name;
- a banality: a well-known fact about the language or a library;
- vagueness: "for correct operation", "so that everything works properly";
- negation: lists what the code does not do — "does not switch the process to the
  company", "without uploading to storage". For a public API, stating limitations
  is fine: "not thread-safe";
- edit history: a task number, a link to the request, "added at the request of",
  a justification for the reviewer. That belongs in the request description.
