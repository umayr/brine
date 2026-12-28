# The pictures of the documentation

On a throwaway Linux VM with Docker, Podman, Node 22, Python 3, git, curl, openssl and sudo without a password, with a copy of this branch:

    demo/take.sh        # a new lab, five minutes for it to settle, every picture to public/shots/

- `demo/up.sh` starts the lab (Brine of `site.json`'s version, hosts `nas` and `pi`), `demo/down.sh` removes it.
- `node demo/shots.mjs plan editor` takes only those. A failed one leaves its page in `demo/state/failed-*.png`.
- `demo/shots.json` says what each picture must show, `demo/pictures.mjs` how it is taken.
- For a new release: set the version in `site.json`, run `demo/take.sh`, copy `public/shots/` back, look at every picture.
