# Rollback checks

A version from before a feature may not find or look after what users made with it. New tables are noticed by
themselves (`scripts/db-tables.sh`). For anything else, such as new columns that change how an old table is read,
the feature adds a file here, `<feature>.sql`: one query that lists the rows a version without it would mishandle.

- `scripts/kvirt.sh done` runs the checks `main` does not have, read-only, and refuses while one returns rows.
- CI cannot see the database. It does not publish a commit that removes a check of the deployed one unless its
  message has a line `Removes-Check: <feature>.sql`. Run the query first and add the line only when it is empty.
