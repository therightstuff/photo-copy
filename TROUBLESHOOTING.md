# Troubleshoot Photo Copy

Start with the failed operation and the environment where it ran. Capture the
evidence before a retry or restart, then use the handover below if another
agent has the access needed to continue.

## Choose where to investigate

| Where the agent is running | What to check there |
| --- | --- |
| Host | The running Photo Copy app, its launching terminal, the selected workspace and source, and the original Takeout ZIPs if needed. Use the existing app session for a read-only investigation. |
| Devcontainer | The checkout, tests, and isolated reproductions with synthetic or approved fixtures. The default devcontainer mounts the checkout. Host app access, the host catalog, and the photo archives must be checked separately. |

Record the environment, operation, source or affected item, and the time with
its timezone. If you can identify the running executable, record its build
revision. Record the checkout revision separately when you inspect or test
code. If the loaded build or workspace is uncertain, include that uncertainty
before drawing conclusions from a reproduction. See the
[local library guide](LOCAL_LIBRARY.md#build-in-the-devcontainer) for host builds
and the [contributor guide](CONTRIBUTING.md#development-container) for repository
verification.

## Find the first useful error

1. **Locate the run.** Use **Activity** for the current job or **Activity
   history** for a completed, failed, cancelled, or dismissed job. Match the
   operation and time before opening the job. Record the outcome and any error
   displayed beneath its summary.
2. **Find the failing step.** In the expanded log, select **Warnings and
   errors** under **Log level**. Review all matching pages and capture the
   earliest relevant warning or error, the operation it names, and the
   affected item or source if shown. A completion message may summarize an
   earlier problem. Individual file warnings can also be present in a job that
   completed.
3. **Read the surrounding output.** Switch to **All levels** and use **Earlier**
   and **Later** as needed. Capture the nearby phase messages and the terminal
   outcome so the next agent can see what succeeded and where progress stopped.
   If the activity record is incomplete, check the host terminal for the same
   run and say which evidence was unavailable.
4. **Record the diagnosis.** Give the observed error, the cause supported by
   the evidence, and the smallest check that would resolve any remaining
   uncertainty. For example, a metadata sidecar warning can justify checking
   the matching archive entry for one affected item. An inaccessible archive
   leaves that match unverified.

If a browser action fails before a job appears, capture its on-screen message
and the launching terminal output for that attempt. If the app fails to open,
start with the terminal's error and the command used. For a CLI transfer, record
the exit status if available, the relevant terminal output, and the transfer
report if the command printed a report path.

An agent with HTTP access to the running app can also read the log from the
app's existing local address. `GET /api/status` identifies the current job and
`GET /api/activity` lists saved jobs. Match the job by kind and start time, then
read `GET /api/activity/{id}/{page}` using its ID and page numbers from 1 through
its `pages` count. Each unfiltered page is a JSON string. Use the relevant
excerpt in the handover. These reads use the existing process and workspace.

## Hand over between the host and the devcontainer

1. **Define the gap.** Finish the checks you can perform. Hand off only the
   unresolved work that needs the other environment, such as checking a live
   host job or reproducing its error in the devcontainer. Specify the expected
   evidence and any authorized actions. Treat diagnostic handovers as read-only
   unless the user has authorized changes to the affected environment.
2. **Write and pass the handover.** Use the template below. Start the filename
   and title with the creation timestamp in UTC and the receiving environment
   and task. Use `handovers/YYYYMMDDTHHMMSSZ-environment-task.md`, for example
   `handovers/20261218T163519Z-host-gallery-album-migration-verification.md`.
   Check for collisions before writing. Keep the original prefix when adding
   results. The directory is ignored by Git.
   Give the user the repository-relative path and which environment should run
   it. When both agents use the same bind-mounted checkout, the same relative
   path works for both. For separate checkouts, have the user pass the Markdown
   to the receiving agent directly. Keep excerpts local and redact credentials,
   signed URLs, unrelated records, and unnecessary personal data.
3. **Receive and close the loop.** The receiving agent opens the repository
   root, reads [AGENTS.md](AGENTS.md) and the handover, and verifies that the
   requested environment and resources are accessible. It records its findings
   under **Results** in the same file or returns Markdown for the user to pass
   back. The sending agent uses those findings to finish the diagnosis or
   identify the remaining blocker. Keep the handover and results out of commits.

### Prompt for the receiving agent

> Open the Photo Copy repository root in the environment named in the handover.
> Read AGENTS.md, then read the supplied handover. Perform the requested checks
> within its access and action limits. Add your findings under **Results**, or
> return that section as Markdown if you received the handover as text.

### Handover template

```markdown
# <YYYYMMDDTHHMMSSZ> · <Receiving environment and task>

## Goal and environment

State the question, receiving environment, and affected operation, source,
or item. Include the time and timezone, and the app build if known.

## Evidence already checked

Record the job ID or identifying summary, expected and observed behavior,
relevant redacted log excerpts, and the environment of each check.

## Checks requested

List the specific checks, the evidence each should return, and the permitted
actions. Identify any resources the sender could not access.

## Results

Record what was checked, decisive evidence and its source, the confirmed
cause or remaining uncertainty, and any changes made. State the next check
if the evidence is incomplete.
```
