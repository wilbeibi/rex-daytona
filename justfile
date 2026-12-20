project := "rbox-dev"
site_url := "https://rbox-dev.pages.dev"

# list available recipes
default:
    @just --list

# show site branch status
status:
    git status --short --branch

# serve the static site locally
serve port="8788":
    cd public && python3 -m http.server {{port}}

# deploy the site branch to Cloudflare Pages
deploy:
    npx wrangler pages deploy public --project-name={{project}} --branch=site

# print the Cloudflare Pages URL
url:
    @echo "{{site_url}}/"
