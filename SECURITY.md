# Security

## Report a vulnerability

Use [private vulnerability reporting](https://github.com/adit-chandra/wiff/security/advisories/new) on GitHub. Please don't open a public issue. Include the Wiff commit, the client and its version, and steps to reproduce. Fixes go to `main`. Older versions aren't patched.

## What to expect when reviewing untrusted code

Wiff gives a model the patch, both versions of the tracked files, commit subjects and any context you supply. All of that can contain text written to steer the model.

- **A hostile change can influence its own review.** It may hide a problem or invent one. Wiff checks that every hunk is accounted for and that citations point to real lines. It cannot check the model's judgment. Don't use a Wiff review as the only gate on a merge.
- **The model may be able to read files outside the review folder.** Wiff asks both clients for read-only access. It gives Claude Code only file reading and search tools, in the restricted mode that confines them to the review folder and some of Claude Code's own files. Codex can run shell commands in its read-only sandbox, which blocks writes but not reads elsewhere on your disk. Anything the model reads is sent to its provider and could appear in the report. Check a report before you share it.
- **Your repository's Git configuration is trusted.** Clean filters it defines may run when you use `-w`.
- **`--test` runs code from the change.** It runs in Docker without network access or your credentials, with a read-only copy of the source and resource limits. That is only as strong as your Docker setup.

For stricter isolation, run Wiff in a container or virtual machine without personal files. Piping a patch with `--stdin` leaves out the repository, but doesn't stop the client from reading other files.

## In scope

Examples include running code from a reviewed repository without `--test`, escaping the snapshot folder, script or markup injection in the HTML report, terminal escape sequences in the output, and passing credentials to the wrong client.
