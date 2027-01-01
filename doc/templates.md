# Runner Install Templates

Templates control the scripts that set up runners on new instances. GARM ships with built-in system templates for GitHub and Gitea on both Linux and Windows, and for GitHub on OpenBSD. You can create custom templates to modify the bootstrap process.

## OpenBSD

> [!WARNING]
> No job has yet run on an OpenBSD runner set up by GARM. The bootstrap scripts are tested against stub commands, not on OpenBSD.

GitHub publishes no OpenBSD runner. GARM uses [github-act-runner](https://github.com/ChristopherHX/github-act-runner), and the provider must be configured with the URL and SHA-256 of the archive to install. GARM looks up no runner tool for `openbsd`.

- `--os-type openbsd` works for pools, scale sets and templates on GitHub. It is refused on Gitea: there is no runner GARM can install there.
- Only just-in-time (JIT) runner configuration is supported.
- The image must provide `curl`, `node`, `git` and `openssl`.
- The provider has to support `openbsd`.
- Changing an existing pool or scale set to `openbsd` requires `--runner-install-template` with an OpenBSD template.
- The runner is reported idle, which ends the instance token's use, before it starts. If GARM does not accept that report, the runner is not started.

Security limits:

- The runner listener and its jobs share one account, so a job can read the single-use JIT configuration of its own runner.
- The runner archive is not filtered by member path: extracting it safely rests on the pinned SHA-256.

The system template `github_openbsd` is added when GARM starts on a database that has no OpenBSD system template. This also means a deleted `github_openbsd` is created again at the next start. Existing templates are never modified.

## Listing templates

```bash
# All templates
garm-cli template list

# Filter by forge type and OS
garm-cli template list --forge-type github --os-type linux
```

## Viewing a template

```bash
garm-cli template show <TEMPLATE_NAME_OR_ID>
```

## Creating a custom template

Write your template script to a file, then create it in GARM:

```bash
garm-cli template create \
  --name my-custom-template \
  --description "Custom runner setup with extra packages" \
  --forge-type github \
  --os-type linux \
  --path /path/to/my-template.sh
```

## Cloning an existing template

Start from a built-in template and modify it:

```bash
# Copy the system template to a new name
garm-cli template copy system-github-linux my-custom-template

# Edit the template in the built-in TUI editor
garm-cli template edit my-custom-template

# Or edit it in your own $EDITOR
garm-cli template edit my-custom-template --external
```

Templates are syntax-checked when created or updated. If the template fails to parse, the CLI shows the error and drops you back into the editor instead of saving a broken template. If a template error only surfaces when the template is rendered for a runner (for example a missing key in the template context), the runner reports the error back to GARM and is marked as `failed`, so the problem shows up in the runner's status events instead of leaving the runner stuck in `installing`.

You can also download a template to a file for inspection:

```bash
garm-cli template download my-custom-template --path /tmp/my-template.sh
```

## Using a template with a pool

Specify the template when creating or updating a pool:

```bash
# At creation
garm-cli pool add \
  --runner-install-template my-custom-template \
  --repo <REPO_ID> \
  --provider-name lxd_local \
  --image ubuntu:22.04 \
  --flavor default \
  --tags ubuntu

# Or update an existing pool
garm-cli pool update <POOL_ID> --runner-install-template my-custom-template
```

## Restoring system templates

If you've modified a system template and want to restore the defaults:

```bash
garm-cli template restore
```

## Deleting a template

> [!IMPORTANT]
> You cannot delete a template that is in use by a pool or scale set.

```bash
garm-cli template delete <TEMPLATE_NAME_OR_ID>
```
