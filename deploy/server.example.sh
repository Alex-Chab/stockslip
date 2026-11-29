# Production SSH connection. Copy to deploy/server.local.sh (git-ignored) and
# fill in. The user needs passwordless sudo for Docker and Caddy.
prod_ssh() { ssh -i ~/.ssh/YOUR_KEY -o IdentitiesOnly=yes YOUR_USER@YOUR_SERVER "$@"; }
