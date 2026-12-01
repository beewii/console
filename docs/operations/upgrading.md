# Upgrading

Every release embeds its migrations. To upgrade:

1. Read the release notes of every version between the deployed one and the
   target, and apply what they ask before starting.
2. Back up the database.
3. Apply migrations with the owner URL, `console migrate up`, or let `serve`
   apply them when `CONSOLE_DATABASE_AUTO_MIGRATE=true`. In production, run them
   separately and keep owner credentials out of runtime processes; see
   [Deployment](deployment.md).
4. Replace every `serve` and `worker` process with the new version.
5. Check anonymously that the source link on the sign-in page serves the
   source of the deployed revision.

Prefer a forward fix to a rollback once production writes happened.
`console migrate down` reverts one migration at a time, and some down
migrations discard data: the pages that describe a feature say which.

## Source URL requirement

`CONSOLE_SOURCE_URL` is required outside development. Every command that loads
the configuration (`serve`, `worker`, `migrate` and the others) fails
validation without it. Set it to the public https location of the source code
of the deployed build, including your own changes: every page links to it, as
AGPLv3 section 13 requires.
