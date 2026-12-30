<!-- Use a Conventional Commit title such as "fix(store): keep files that are being read".
     Squash merging uses this title as the default subject on main. -->

## What changes for users?

<!-- Describe the problem, the result and any related issue. -->

## How did you check it?

<!-- Give the reproduction steps, observed results and any checks you skipped. A temporary test or a before-and-after comparison is fine. Say what happens to requests that arrive during the change. -->

## Compatibility and rollout

<!-- Describe any change to requests, answers, the configuration or the files on disk. Write "None" if there is no rollout impact. -->

## Checklist

- [ ] Used Conventional Commits for the PR title and each commit in this branch.
- [ ] Signed off each commit I authored with `git commit -s` under the [DCO](https://github.com/qumine/cache/blob/main/CONTRIBUTING.md#dco-sign-off).
- [ ] Kept commits focused, independently testable and easy to revert where practical.
- [ ] Explained what would catch a regression, or why the checks above are enough.
- [ ] Updated the relevant docs, examples and Unreleased notes for user-visible changes.
- [ ] Checked the diff for generated files, private data and unrelated changes.
