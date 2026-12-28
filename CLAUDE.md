# CLAUDE.md — prq

prq は、pull request が merge できるか、できないなら何が止めているかを、1 回の呼び出しで 1 行の JSON にして答える、
読むだけの Go の CLI。使い方、出力の field、exit code の契約は `prq --help`、いつ使うかは [README.md](README.md)、
出力の全部の仕様と、決定とその理由は [docs/design.md](docs/design.md) にある。

## 配置（依存の向き: cmd/prq → fetch → gh・synth。gh・synth・version は repo の中の何も import しない）

- `cmd/prq` — 引数、対象の pull request の決定、JSON の出力、exit code。`main.go` が本物の IO を `deps` にまとめ、
  `run.go` は渡された `deps` と stream だけを使う。`gh`・`synth`・`version` も直接 import する。
- `internal/fetch` — GraphQL の query、ページ送り、`mergeable` が `UNKNOWN` の間の聞き直し、答えから `synth.Input` への
  変換。通信は `gh.Doer`、待ちは `SleepFunc` として受け取る。
- `internal/gh` — GraphQL の client（認証は `gh` CLI のもの）と、失敗の exit 3 と 4 への分類。
- `internal/synth` — `Input` から判定の `Report` を作る。純粋で、標準ライブラリだけを使う。
- `internal/version` — build の版（ldflags で注入し、無ければ Go が binary に埋めた module の版か VCS の stamp）。

GitHub と通信するのは `internal/gh` だけ、git を読むのは `cmd/prq/main.go` だけ。層の契約の正本は、各 package の冒頭の
doc comment。

## 変えると利用者が壊れるもの

major を上げるときにだけ変えるものの一覧は、README の「Compatibility」にある。出力と exit code を読む利用者:

- dotfiles の `claude-task-check` と `claude-lead-brief`。`furrow_tasks.py` の `ask_prq` が、`state`・`draft`・`head`・
  `blockers`・`non_blocking`・`annotations`・`pending`・`degraded` を読み、赤い行の `FAILING` と、`annotations` の行の
  ` says: ` を探す。exit code が 3 以上なら、stderr の `error` の `code` と `message` を読む。` says: ` と stderr の形は
  README の一覧に無いが、変えればここが壊れる。
- dotfiles の hook `claude-pr-state-guard`、skill `agent-teams` と `condition-wait`、projects の `CLAUDE.md`。exit code
  と、`state`・`draft`・`blockers`・`non_blocking`・`annotations` の読み方を Claude に教える。
- cifail。赤い check の行が示す `cifail --run <id> -R <repo>` を受ける。また、同じ commit の run のうちどれを数えるかの
  規則（`internal/synth` の `current`）は、cifail の `internal/current` と同じにしてある。変えるときは、両方を一緒に
  変える。

## 規約

- push の前に `sh scripts/check.sh` を実行する。見るのは Go の側だけで、CI の Go の check との違いは、その冒頭の
  コメントにある。golangci-lint と govulncheck は、PATH に無ければ飛ばされる。
- commit は [docs/commit-convention.md](docs/commit-convention.md) に従う。push の前に
  `glyph lint --range origin/main..HEAD` をかける。
- hub の `.github` repo の fleet-sync が配るファイルは編集しない。次の実行で上書きされる。一覧は
  [fleet-sync.yml](https://github.com/akira-toriyama/.github/blob/main/.github/workflows/fleet-sync.yml) の `MANIFEST=`
  の行にあり、ほかに `.github/dependabot.yml` も配る。workflow のうち `build.yml`・`govulncheck.yml`・`release.yml`・
  `update-tap.yml` は、この repo のもの。
- release は、`main` への push のたびに `release.yml` が作り直す draft を公開すること。tag は、公開のときに GitHub が
  作る。人間が承認するまで公開しない。確かめ方と公開の手順の正本は、hub の
  [docs/go-release.md](https://github.com/akira-toriyama/.github/blob/main/docs/go-release.md)。
