#!/usr/bin/env bash
# scripts/release/localize-notes.sh — 把发布说明里的英文标题「⚠ BREAKING CHANGES」改为中文。
#
# 这个标题写死在 release-please 的模板里，配置文件改不了（其余小节标题由 release-please-config.json
# 的 changelog-sections 指定）。它出现在三处，workflow 在两个时机分别调用本脚本改掉：
#
#   1. Release PR 正文 + Release PR 分支上的 CHANGELOG.md
#      —— release-please 创建 Release PR 之后调用（用法 1）。release-please 下次更新 Release PR
#      会重新生成这两处；更新时机不触发本脚本，但更新只会重排条目、标题仍是英文，合并后由
#      用法 2 在 Release 页面上兜底。已是中文时什么都不做。
#   2. 合并后自动创建的 GitHub Release 正文
#      —— Release 页面的正文由 release-please 自己的模板生成，不取自 Release PR 正文
#      （v0.17.0 实测：PR 正文已是中文，页面仍是英文），所以 Release 创建后要单独改一次（用法 2）。
#
# 用法：
#   localize-notes.sh '<release-please 输出的 prs>'        # 用法 1：本地化 Release PR
#   localize-notes.sh --release '<release-please 输出的 releases>'  # 用法 2：本地化 GitHub Release
#   prs / releases 分别是 release-please action 的同名输出（JSON 数组；prs 元素含 number 与
#   headBranchName，releases 元素含 tag_name）。Release PR 不按标签查询：标签查询走搜索索引，
#   刚加上的标签要过一会儿才查得到，会漏掉刚创建的 PR。
#
# 前置：gh 已登录（GH_TOKEN）；在仓库检出里运行，git 能推送 Release PR 的分支且已设置提交身份。
set -euo pipefail

FROM='### ⚠ BREAKING CHANGES'
TO='### ⚠ 破坏性变更'

if [[ "${1:-}" == "--release" ]]; then
  RELEASES="${2:?用法：localize-notes.sh --release '<releases json>'}"
  mapfile -t releases < <(jq -r '.[] | .tag_name' <<<"$RELEASES")
  for tag in "${releases[@]}"; do
    body="$(gh release view "$tag" --json body --jq .body)"
    if [[ "$body" == *"$FROM"* ]]; then
      printf '%s\n' "${body//"$FROM"/"$TO"}" | gh release edit "$tag" --notes-file -
      echo "$tag：Release 正文标题已改为中文"
    fi
  done
  exit 0
fi

PRS="${1:?用法：localize-notes.sh '<release-please 输出的 prs>'}"

mapfile -t prs < <(jq -r '.[] | "\(.number) \(.headBranchName)"' <<<"$PRS")

for pr in "${prs[@]}"; do
  number="${pr%% *}" branch="${pr#* }"

  body="$(gh pr view "$number" --json body --jq .body)"
  if [[ "$body" == *"$FROM"* ]]; then
    printf '%s\n' "${body//"$FROM"/"$TO"}" | gh pr edit "$number" --body-file -
    echo "PR #$number：正文标题已改为中文"
  fi

  git fetch -q origin "$branch"
  git switch -q -C "$branch" "origin/$branch"
  if grep -qxF "$FROM" CHANGELOG.md; then
    perl -pi -e "s/^\Q$FROM\E\$/$TO/" CHANGELOG.md
    git commit -q -m 'chore: 发布说明的破坏性变更标题改为中文' -- CHANGELOG.md
    git push -q origin "$branch"
    echo "$branch：CHANGELOG.md 标题已改为中文"
  fi
done
