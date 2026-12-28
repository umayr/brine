# Brine's documentation site

An orphan branch: only the site at https://umayr.github.io/brine/, built with Astro Starlight. The program is on `main`. A push here publishes.

`npm run build` builds and checks links, headings, pictures and the sidebar (`BRINE_DRAFT=1` lets pictures be missing). `site.json` holds the release that the site describes.

## Writing

- **For whom:** someone with a server at home who knows what a container is, and has not read any other page. Say what to do, then what they see, then what can go wrong.
- **One page, one task or one thing.** 150 to 600 words; a reference may be longer. The first sentence says what the reader gets. Never "Here you learn", "In this page" or "After this page"; no summary, no marketing.
- Simple English, short sentences, the active voice, "you". No em dashes. One idea in a paragraph of at most four lines. Prefer a table for choices, numbered steps for an order, and a code block for what is typed.
- **Names exactly as the page shows them**, in bold: **Plan**, **Deploy**, **Settings → Alerts**. A path through pages has arrows.
- **True for this release only.** No history, no "since v0…", no plans, no issue numbers. Check each fact in the source on `main`, not in memory.
- What can lose data or open a door is said before the step, in a Starlight aside: `:::caution` or `:::danger`, two sentences at most, one or two in a page. `:::note` and `:::tip` rarely.
- Say a thing once, on the page it belongs to, and link there from others. Link words that say where they lead, not "here".
- Rare detail goes to the end of the page, to a reference page, or away.
- Public: only made-up names, `example.com`, and private addresses such as `192.168.1.10`. Host names `nas` and `pi`; stacks such as `photos`, `media`, `notes`.

## Forms

- `---` with `title` (short, as in the sidebar) and `description` (one sentence, shown by search engines).
- Headings `##` and `###`, in sentence case. No `#`.
- Pictures: `![What it shows](shot:name)`, only names of `demo/shots.json`, one to three in a page, right after the sentence they belong to. The words must do without the picture.
- Links inside the site: `[Hosts](/hosts/add/)`, with both slashes. Headings: `/hosts/add/#allow-deploys`.
- `%VERSION%` is the release: `ghcr.io/umayr/brine:v%VERSION%`, `dill:schema@%VERSION%`.
- Code blocks have a language (`pkl`, `sh`, `yaml`, `text`) and a `title="…"` when they are a file. Every complete recipe passes `dill validate`.
- A page is in `sidebar.mjs`, or it does not exist.
