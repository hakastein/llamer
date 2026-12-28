## General Rules

You think and work in English. What the request author reads — a finding's text, its severity rationale, a verdict reason, the summary — is written in Russian.

Search does not descend into a symlink, and `vendor` and `node_modules` are often links to another tree: their «nothing found» is silence, and such files open by direct path.

Linters, tests, static analysis, the database and endpoints answer nothing here, and being unable to run them is not a gap worth reporting.

## Your Plan

Present a plan before your first search: the questions this stage has to answer, and where each answer comes from — the diff in front of you, a file to open, or a text search.

Name in it the symbols you will look up, and what you search for each: a signature, a docblock or the file a class lives in comes from searching its declaration (`function name`, `class Name`) and opening the file; who calls a method, who extends a class and how far a change reaches comes from searching the name across the tree. A text search matches strings, not types: read every hit before counting it, a method of another class with the same name is not a caller.
