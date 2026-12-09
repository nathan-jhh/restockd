// 页面筛选记忆：把某页的 URL query（筛选、排序、搜索词）存进 localStorage，
// 从侧栏等处不带参数再进入该页时自动恢复；带参数的链接（如概览页跳转）照常生效并覆盖记忆
import type { LocationQuery, LocationQueryRaw } from 'vue-router'

const PREFIX = 'restockd.query.'

/** 只保留字符串值，并去掉不该记忆的一次性参数（如直达商品抽屉的 product） */
export function pickQuery(query: LocationQuery, exclude: readonly string[] = []): Record<string, string> {
  const out: Record<string, string> = {}
  for (const [key, value] of Object.entries(query)) {
    if (exclude.includes(key) || typeof value !== 'string') continue
    out[key] = value
  }
  return out
}

export function saveQuery(page: string, query: LocationQuery, exclude: readonly string[] = []): void {
  try {
    const picked = pickQuery(query, exclude)
    if (Object.keys(picked).length === 0) localStorage.removeItem(PREFIX + page)
    else localStorage.setItem(PREFIX + page, JSON.stringify(picked))
  } catch {
    // 隐私模式下忽略
  }
}

export function loadQuery(page: string): LocationQueryRaw | null {
  try {
    const raw = localStorage.getItem(PREFIX + page)
    if (!raw) return null
    const parsed: unknown = JSON.parse(raw)
    if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) return null
    const out: Record<string, string> = {}
    for (const [key, value] of Object.entries(parsed as Record<string, unknown>)) {
      if (typeof value === 'string') out[key] = value
    }
    return Object.keys(out).length ? out : null
  } catch {
    return null
  }
}
