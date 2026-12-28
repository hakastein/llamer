---
name: refuting-review-findings
description: Use when passing verdicts on already-recorded MR review findings
---

# Verdict on a finding

## Overview

Only code that implies the opposite of a finding's claim refutes the finding.
No such code — the finding stands.

## What Refutes

Cite the code that disproves the claim: a call site, a preceding guard
condition, a check in a parent class.

A finding that contradicts itself, or asks the author to check something
instead of making a claim, is refuted: it asserts no defect.

## Severity

Judge on the scale the finding was written on: behaviour — by the consequence
for the data and the user, quality — by the cost of a future edit.

## Common Mistakes

- "This is a nitpick", "the code works", "readability is no reason" — the task
  of the stage that wrote the finding is not yours to judge; these are not
  refutations.
- "Nothing breaks" — this does not lower the severity of a quality finding.
