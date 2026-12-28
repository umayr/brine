# Brine's documentation site

An orphan branch: only the site at https://brine.umayr.ca, built with Astro Starlight. The program is on `main`. A push here publishes.

`npm run build` builds and checks links, headings, pictures and the sidebar (`BRINE_DRAFT=1` lets pictures be missing). `site.json` holds the release that the site describes.

## Writing

- **For whom:** someone with a server at home who knows what a container is, and has not read any other page. Say what to do, then what they see, then what can go wrong.
- **One page, one task or one thing,** and as little of it as gets the reader there. A page shows at most 300 words and five headings; a reference may be longer.
- **Tell the reader what to do.** Titles and headings of tasks are commands: "Add a host", "Take over", not "Host pairing". A step starts with a verb and is one action: "Press **Plan**." Not "You can", "It is possible to", "should" or "in order to".
- **The common way first, alone.** What few readers need goes to the end in `<details>` with a `<summary>` that says when to open it, at most four in a page. What nobody needs goes away: what the page shows anyway, how Brine does it inside, limits that nobody at home reaches.
- The first line says what the reader gets, in one sentence of at most 15 words. Never "Here you learn"; no summary, no marketing.
- Simple English. A sentence has one idea and at most 15 words or so, a paragraph at most three sentences. No em dashes. Steps for an order, a table for choices and for "You see / Do", a code block for what is typed.
- Models to copy: `start/install`, `start/how-a-deploy-works`, `updates/images`, `recipes/basics`.
- **Names exactly as the page shows them**, in bold: **Plan**, **Deploy**, **Settings → Alerts**. A path through pages has arrows.
- **True for this release only.** No history, no "since v0…", no plans, no issue numbers. Check each fact in the source on `main`, not in memory.
- What can lose data or open a door is said before the step, in a Starlight aside: `:::caution` or `:::danger`, two short sentences at most, one in a page, two if both can hurt. `:::note` and `:::tip` rarely.
- Say a thing once, on the page it belongs to, and link there from others. Link words that say where they lead, not "here".
- Rare detail goes to the end of the page, to a reference page, or away.
- Public: only made-up names, `example.com`, and private addresses such as `192.168.1.10`. Host names `nas` and `pi`; stacks such as `photos`, `media`, `notes`.

## Forms

- `---` with `title` (short, as in the sidebar) and `description` (one sentence, shown by search engines).
- Headings `##` and `###`, in sentence case. No `#`.
- Pictures: `![What it shows](shot:name)`, only names of `demo/shots.json`, one or two in a page and only where they help the reader find something, right after the sentence they belong to. The words must do without the picture.
- Links inside the site: `[Hosts](/hosts/add/)`, with both slashes. Headings: `/hosts/add/#allow-deploys`.
- `%VERSION%` is the release: `ghcr.io/umayr/brine:v%VERSION%`, `dill:schema@%VERSION%`.
- Code blocks have a language (`pkl`, `sh`, `yaml`, `text`) and a `title="…"` when they are a file. Every complete recipe passes `dill validate`.
- A page is in `sidebar.mjs`, or it does not exist.
