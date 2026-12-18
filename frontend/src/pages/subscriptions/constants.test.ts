import assert from "node:assert/strict"
import test from "node:test"

import {
  buildSourceIdsPayload,
  formatDefaultStorageOptionText,
  formatStorageCompactLabel,
  formatStorageIdentity,
  formatStorageOptionLabel,
  resolveDefaultStorageOption,
  resolveSelectedSourceIds,
  sortSubscriptionSources,
} from "./constants.ts"
import type { PrepareSourceOption, StorageOption } from "./types.ts"

const sampleStorages: StorageOption[] = [
  {
    id: "ol-nas",
    name: "家里NAS",
    type: "openlist",
    enabled: true,
    username: "admin",
    account_label: "admin @ 192.168.1.2:5244",
  },
  {
    id: "主力115",
    name: "主力115",
    type: "115",
    enabled: true,
    uid: "89231102",
    cookie_count: 2,
    account_label: "UID 89231102 · 2终端",
    is_default: true,
    aliases: ["主力115 微信小程序", "uid:89231102"],
  },
]

test("resolves default storage by alias and formats clear cloud + account labels", () => {
  const def = resolveDefaultStorageOption(sampleStorages, "主力115 微信小程序")
  assert.equal(def?.id, "主力115")

  assert.equal(
    formatStorageIdentity(sampleStorages[0]),
    "OpenList · 家里NAS（admin @ 192.168.1.2:5244）"
  )
  assert.equal(
    formatStorageOptionLabel(sampleStorages[1], true),
    "115网盘 · 主力115（UID 89231102 · 2终端） · 默认"
  )
  assert.equal(
    formatDefaultStorageOptionText(sampleStorages, "uid:89231102"),
    "默认云盘（115网盘 · 主力115（UID 89231102 · 2终端））"
  )
  assert.equal(
    formatStorageCompactLabel(sampleStorages, "", "主力115"),
    "115网盘 · 主力115（UID 89231102 · 2终端）（默认）"
  )
  assert.equal(
    formatDefaultStorageOptionText([], ""),
    "默认云盘（暂未配置可用云盘）"
  )
})

test("sorts subscription sources and preserves explicit click-order priority", () => {
  const sources: PrepareSourceOption[] = [
    { id: "pt-hd", name: "HDHome", plugin_type: "pt" },
    { id: "hexpool", name: "HexPool 协作池", plugin_type: "hexpool" },
    { id: "dian-1", name: "颠影 115", plugin_type: "dian115" },
    { id: "pansou-1", name: "盘搜", plugin_type: "pansou" },
    { id: "tg-1", name: "TG 频道", plugin_type: "tg" },
    { id: "future-plug", name: "新插件", plugin_type: "custom_cloud" },
  ]

  // Default order: TG -> PanSou -> HexPool -> Dian115 -> future independent plugin -> PT.
  const ordered = sortSubscriptionSources(sources)
  assert.deepEqual(
    ordered.map(s => s.id),
    ["tg-1", "pansou-1", "hexpool", "dian-1", "future-plug", "pt-hd"]
  )

  // Empty bound list defaults to all sources in recommended default order.
  assert.deepEqual(
    resolveSelectedSourceIds(sources, []),
    ["tg-1", "pansou-1", "hexpool", "dian-1", "future-plug", "pt-hd"]
  )

  // Selecting all available sources in default order produces [] (unrestricted default).
  assert.deepEqual(
    buildSourceIdsPayload(sources, ["tg-1", "pansou-1", "hexpool", "dian-1", "future-plug", "pt-hd"]),
    []
  )

  // Selecting all available sources in CUSTOM click order preserves the exact order!
  assert.deepEqual(
    buildSourceIdsPayload(sources, ["hexpool", "dian-1", "tg-1", "pansou-1", "future-plug", "pt-hd"]),
    ["hexpool", "dian-1", "tg-1", "pansou-1", "future-plug", "pt-hd"]
  )

  // Selecting a subset preserves exact click order (first clicked = leftmost).
  assert.deepEqual(buildSourceIdsPayload(sources, ["dian-1", "tg-1"]), ["dian-1", "tg-1"])

  // Resolving explicit bound IDs preserves left-to-right order and supports hexpool_rapid alias.
  assert.deepEqual(resolveSelectedSourceIds(sources, ["hexpool_rapid", "tg-1", "dian-1"]), [
    "hexpool",
    "tg-1",
    "dian-1",
  ])
})
