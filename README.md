# rex-daytona site (`site` branch)

Static website for [rex-daytona (`rbox`)](https://github.com/wilbeibi/rex-daytona). Cloudflare Pages serves `public/` directly with no build step.

## Preview locally

```sh
just serve
```

Or without `just`:

```sh
cd public && python3 -m http.server 8788
```

Open `http://127.0.0.1:8788/`.

## Deploy

Push to the `site` branch to run [.github/workflows/deploy.yml](.github/workflows/deploy.yml), which deploys `public/` to Cloudflare Pages with `cloudflare/wrangler-action@v3`. The workflow expects two repository secrets:

- `CLOUDFLARE_API_TOKEN`
- `CLOUDFLARE_ACCOUNT_ID`

To deploy from a local checkout instead, run:

```sh
just deploy
```

## Changing the Pages project name or URL

One variable sets the Cloudflare Pages project name (`rbox-dev`) in `justfile` (`project`) and in `.github/workflows/deploy.yml` (`PAGES_PROJECT`). If you change the site URL from `https://rbox-dev.pages.dev`, update `justfile`, `public/index.html`, `public/robots.txt`, `public/sitemap.xml`, and `public/llms.txt`.
