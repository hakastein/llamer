---
name: reviewing-business-logic
description: Use when a diff, a branch or a merge request has to be checked for correctness on its merits — whether the change does what the task asked for
---

# Reviewing business logic

## Overview

The subject is correctness on the merits: whether the change does what was
asked, and what happens to the data.

## What Is Judged

Completeness of a set: every value of a lookup table, every exit path of a
transaction, every field and relation when copying. Money. Integrity: partial
writes, orphans on deletion. Access and isolation of tenant data.

In code that calculates money, name the moment of rounding: is each line
rounded, only the total, or both — and does that match the second place where
the same amount is calculated again.

## What Is Not Yours

Architecture, readability and class size, tests, docblocks, formatting — other
stages.
