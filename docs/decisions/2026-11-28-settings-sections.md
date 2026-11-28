# Decision 2026-11-28-settings-sections

- **Status:** Accepted
- **Date:** 2026-11-28
- **Source:** Willem on CLR-321: the Settings page as a settings screen, a menu of its sections in a narrow left column and the chosen section in the wider right one, in the width the page has now, the most often changed first. The breakdown below is the agent's, stated in its report for Willem's review.

## Decision

1. **The Settings page has two columns.** This amends "one column in the same order on every page" of decision 2026-11-27-web-look for this page only. The left column is a menu of the sections; the right one shows the chosen section only. Together they keep the page's width. In a narrow window the menu is a row above the section.
2. **The sections, in this order:** Hosts and skills (the hosts and skill packages for all projects, then strict host blocking), Runs (parallel runs, transcripts), Runner (version and update, stop, the CA), Web page (port, turn off), Advanced (what is set in config.json, the commands that stay in the terminal).
3. **One page, not one per section.** The URL's hash names the section (`settings.html#runs`), so a link and the back button open it; no hash opens the first.

## Reason

1. The page had grown into one long list where nothing had more weight than the rest.
2. Hosts and skill packages change most often: a refused host is the usual reason to open the page. Update comes with each release. The port, turning the page off and what has no command change rarely.
3. One page keeps one script and one load of the config, and needs no new route.
