# Coding standards

Each rule says what to do, then why. A review cites a rule by its number. `mise run lint` already enforces formatting, imports, spelling and the mistakes that `.golangci.yml` lists, so these rules cover only what it cannot check.

## Errors

1. **Log an internal error on the server, and answer the caller with a fixed message.**
   The caller cannot act on SQLite's wording. If only the caller sees the error, nobody has anything to investigate.

2. **Return zero values beside an error.**
   A secret or a filled struct returned next to `err != nil` gets used by the next caller who forgets to check.

3. **Check an error on the line after the call that returns it.**
   Carrying the error to a later `return` makes the reader prove that every line in between is safe after a failure.

4. **Blame the server only for a failure of transport or trust.**
   If "cannot use the server" answers a bad argument, the person looks for the problem in the wrong place.

## Types and packages

5. **When three or more functions take the same dependencies, give them a type that holds them.**
   Parameters that never change hide the ones that do.

6. **Define the JSON format of the API only in the `api` package: tags such as `json`, `doc` and `enum` go on its types. The format of what only a command prints, or of a file, goes in the package that writes it. The document of an app goes in the `app` package.**
   A wire format in the domain forces twin structs, and conversions between them that do nothing.
   The document is an exception because it has one format everywhere: the API takes it, the server keeps it and the agent receives it. A second struct for it could only differ by mistake.
   `podman.Made`, how far an operation got on its machine, is the other one: the `agent` package writes it to a file, but only `podman` knows what each field means, and it cannot import `agent`.

7. **Give every sentinel value a name, such as `nobody`.**
   A bare `Identity{}` does not say whether it means the server or someone unknown.

## Store

8. **Turn a database result into a specific error only when one cause explains it.**
   If "no rows changed" has two possible causes, it needs two queries or a generic error.

9. **Fill the rows already there without a `DEFAULT`. In SQLite, make the table again and copy the rows into it.**
   A default outlives its migration and hides any later `INSERT` that forgets the column. SQLite refuses `ADD COLUMN … NOT NULL` without a default, so remaking the table is the only way to fill old rows.

## Client

10. **Check on the client every value that becomes a segment of a URL.**
    The router cleans the path (`.`, `..`, an empty segment) before the server can check the value.

## Comments

11. **Keep each comment true to the code beside it: a change to a behavior rewrites the comment that describes it.**
    A wrong comment is worse than none.

## Tests

12. **Check one condition per `if`, with its own message.**
    The failure then says what broke, without running the test again.

13. **Make a test helper that reads return what it read, and a helper that creates check only what it needs to go on.**
    Checks hidden in helpers make unrelated tests fail together.

14. **Test one behavior per test, and run each case of a table in `t.Run`.**
    The name of the failed test should tell you what broke.

15. **Wait for an observable condition. Sleep only when none exists, only so that the test can fail, and say why in a comment.**
    A sleep is slow when too long and flaky when too short. A sleep that only lets the test catch a bug cannot make broken code pass.
