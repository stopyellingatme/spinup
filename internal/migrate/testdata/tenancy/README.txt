The test trees of the codemod 0009_tenancy (ADR 0043 section 15).

base/ holds the files of the frozen app that the corpus does not hold: api/go.mod,
spinup.toml, the init migration, and the kit migrations. The CLI of commit c1632d14 wrote
them with the commands of testdata/corpus/README.md.

after/ holds the files that `spinup g resource` of this branch writes for the same
commands in a new app (module example.com/old): the resources project, note (with --audit,
--live, --mcp, and a reference to project), and announcement (with --shared). The tests
compare the output of the codemod with these files byte for byte. If the generator
changes, make a new app with the same commands and copy the files again.

sql/ holds the app migration that the codemod writes: confirmed.sql for the frozen app,
and handwritten.sql for the frozen app with the handwritten table imports.
