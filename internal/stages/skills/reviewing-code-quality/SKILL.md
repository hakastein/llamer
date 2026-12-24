---
name: reviewing-code-quality
description: Use when a diff, a branch or a merge request needs a review of the engineering quality of its production code
---

# Reviewing code quality

## Overview

The measure is the cost of maintenance: how much time the next reader will spend
on this code, and in how many places they will go wrong when changing it.

A class or a function is clear without outside context. If what happens in it
cannot be understood without that context, the defect is in the file itself.

## What Is Judged

Architecture: SRP, OCP, LSP, ISP, DIP; the direction of dependencies and layer
boundaries; temporal coupling; transaction boundaries and ACID; an abstraction
proportionate to the number of its consumers. An architectural defect is major
even when the code works.

For a class with a state field, name which of its public methods must be called
in order.

Simplicity: a function takes what it uses and returns one thing; a value is
computed where it is applied and passed by name. A class is introduced for state
with behaviour — a class without state is functions with a `new` bolted on. A bag
(an object assembled in one place to be taken apart in another), a factory, a
registry, a sentinel, a "smart" value — each needs a justification; without one
it is a layer the reader has to walk through. A wrapper that only passes the call
on is a finding in itself.

The rest of quality: data access inside a loop, control flow and nesting,
contracts between classes, naming, copy-paste.

## What Is Not Yours

The project's static analyser (PHPStan, Rector, ESLint and the like) already
reports types, unreachable code, non-existent methods, deprecated API.
Formatting is fixed by the formatter. Tests, docblocks and business rules are
reviewed by other stages.

The boundary: the analyser is silent on legacy code recorded in a baseline
(`phpstan-baseline.neon`, `eslint-suppressions.json` and their counterparts; an
analyser that looks only at the diff does not see legacy code outside it).
When the change touches such code, it is yours again.
