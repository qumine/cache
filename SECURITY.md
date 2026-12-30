# Reporting a security concern

[Report a vulnerability privately on GitHub](https://github.com/qumine/cache/security/advisories/new), or choose **Report a vulnerability** in the repository's **Security** tab. Keep sensitive details out of public issues and pull requests.

## What to include

- The affected version or commit, your configuration and what you expected.
- The impact. These matter most: a file that doesn't match its checksum is handed out, a request makes the cache connect to an address outside its sources, or one client keeps others from using it.
- A minimal example with made-up sites and files.

Remove private addresses and host names before sharing.

## Coordinating a fix

Maintainers can use a private advisory to track affected versions, coordinate a fix and agree on disclosure. Once disclosure is appropriate, they add the fixed release and any upgrade steps to the changelog.
