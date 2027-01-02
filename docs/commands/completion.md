# spinloop completion

Tab completion for bash, zsh, and PowerShell.

```sh
source <(spinloop completion bash)   # add to ~/.bashrc
source <(spinloop completion zsh)    # or ~/.zshrc (needs compinit)
spinloop completion powershell | Out-String | Invoke-Expression   # or $PROFILE
```

Homebrew installs the bash and zsh completions for you.

## What completes

TAB completes commands, flags, and — context-aware — the values that follow
them:

- provider names after `-p` (honouring a `--providers` override on the line)
- harness names after `-H`, `--harness`, or `--set`
- your [registered aliases](alias.md) wherever a Spinloop path goes —
  `spinloop unalias <TAB>` offers exactly the names you have
- the fleet's node names after `up` in a fleet directory — the Spinloop slot
  elsewhere
- the fleet's node names after `logs`' `--node`/`-n`, plus `gateway`
  alongside them when the fleet declares a [gateway section](../reference/fleet-file.md#gateway) —
  `logs` is the one command that reads the gateway, so it is the one
  command that completes the name
- the supported shells after `completion`

## See also

- [`spinloop alias`](alias.md) — the names completion offers
