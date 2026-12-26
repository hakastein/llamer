---
name: reviewing-unit-tests
description: Use when reviewing unit tests that are already written — a file, a test directory or a diff with tests
---

# Reviewing unit tests

## Overview

A test must fail if and only if behaviour is broken. Check every case:

1. Which mutation of the production code makes it fail? If you cannot name one,
   it is a finding: the test catches nothing.
2. Which edit makes it fail without changing behaviour? If you can name one, it
   is a finding: the test is brittle.

## A Test That Catches Nothing

The assertion passes with any implementation:

- it checks a type or non-emptiness instead of the value;
- it checks a sum, a length or a count instead of the values themselves;
- it checks what the mock returned, not what the code computed.

## A Brittle Test

The assertion compares text meant for a human verbatim: an error message, a log
line, help text, command output, an interface label. Such a test has to be edited
every time the wording changes.

In the finding, say what to check instead of the text:

- for an error — its type, code or fields;
- for output — the value the code computed, without the phrase around it;
- for a snapshot of the whole output — the specific values the test was written
  for.

```
// Bad: fails on any edit of the message
assert error.message == "Insufficient funds: 500 needed, 300 available"

// Good: fails if the reason or the amount is wrong
assert error is InsufficientFunds
assert error.shortage == 200
```

Comparing a string verbatim is right when a program parses it (a protocol, a file
format, a JSON key, an error code) or when the function under test returns it
(formatting an amount, escaping, a slug).
