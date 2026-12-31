#!/usr/bin/env bash
# 사용: week-range.sh [주(2026-W52)] [며칠 전(기본값 14,21)]
# 한 줄에 <주> <월요일> <다음 월요일(제외)>을 쓴다. 주가 없으면 며칠 전이 든 주다.
# 14일 전이 든 주는 7일 창이, 21일 전이 든 주는 14일 창이 요일과 관계없이 닫혀 있다.
set -euo pipefail
jq -nr --arg week "${1:-}" --argjson ago "[${2:-14,21}]" '
  def start:
    capture("^(?<y>[0-9]{4})-W(?<n>[0-9]{2})$") // error("주는 2026-W52 꼴이어야 한다")
    # 1월 4일은 언제나 1주에 든다.
    | ("\(.y)-01-04T00:00:00Z" | fromdateiso8601) as $jan4
    | $jan4 + ((.n | tonumber) * 7 - 6 - ($jan4 | strftime("%u") | tonumber)) * 86400;
  (if $week == "" then $ago[] | now - . * 86400 | strftime("%G-W%V") else $week end)
  | . as $w | start as $from
  | if ($from | strftime("%G-W%V")) != $w then error("그 해에 없는 주다") else . end
  | "\($w) \($from | strftime("%Y-%m-%d")) \($from + 7 * 86400 | strftime("%Y-%m-%d"))"'
