# Decision 2026-12-08-setup-without-project

- **Status:** Accepted
- **Date:** 2026-12-08
- **Source:** Willem, CLR-395 ("Remove project creation from the setup wizard for the runner. Point users to the project creation page at the end of the setup wizard, to create their first project."). Amends points 2, 7 and 8 of [2026-11-30-setup-wizard](2026-11-30-setup-wizard.md).

## Decision

1. **The setup has three steps:** Docker, Models, Done. The Project step and its copy of the Add project form are gone; the setup adds no project and its one write is a runner's model key.
2. **Done points to Add project.** While the runner has no project, Done's finish button is "Add your first project", to `project-add.html`, and its "Still missing" line "No project yet." links there too. Once the runner has a project, the button is "Go to the Overview" and Done lists each project's state as before.
3. **Add project is where a new user adds the first project,** so it takes over what the Project step had for one: its hints written for a new user (where the runner token is made in Cinderline and that it is shown once; what the git token may do, with the README's "The git token"), and the reminder `add` gives about CI secrets, with its README link, under the form. Points 3 and 4 are assumptions of CLR-395's run that Willem may veto.
4. After an add, Add project goes to the new project's page, as before; the setup is not opened again.

## Reason

One place adds a project, not two copies of the same form with their own hints. The CI-secrets reminder was shown on the page only after the setup's add, so it moves with the add to keep that safety point.
