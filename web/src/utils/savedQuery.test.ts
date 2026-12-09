// savedQuery 单元测试：node 环境下用内存 localStorage 替身
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { loadQuery, pickQuery, saveQuery } from './savedQuery'

function memoryStorage(): Storage {
  const data = new Map<string, string>()
  return {
    get length() {
      return data.size
    },
    clear: () => data.clear(),
    getItem: (key) => data.get(key) ?? null,
    key: (index) => [...data.keys()][index] ?? null,
    removeItem: (key) => void data.delete(key),
    setItem: (key, value) => void data.set(key, String(value)),
  }
}

beforeEach(() => {
  vi.stubGlobal('localStorage', memoryStorage())
})
afterEach(() => {
  vi.unstubAllGlobals()
})

describe('pickQuery', () => {
  it('keeps string values and drops excluded or array values', () => {
    expect(pickQuery({ stock: 'in_stock', site: 'a,b', product: 'p1', tag: ['x', 'y'] }, ['product'])).toEqual({
      stock: 'in_stock',
      site: 'a,b',
    })
  })

  it('keeps empty strings (stock= means all)', () => {
    expect(pickQuery({ stock: '' })).toEqual({ stock: '' })
  })
})

describe('saveQuery / loadQuery', () => {
  it('round-trips filters', () => {
    saveQuery('products', { stock: '', region: 'hk', q: 'tokyo' })
    expect(loadQuery('products')).toEqual({ stock: '', region: 'hk', q: 'tokyo' })
  })

  it('clears memory when query becomes empty', () => {
    saveQuery('products', { stock: 'in_stock' })
    saveQuery('products', { product: 'p1' }, ['product'])
    expect(loadQuery('products')).toBeNull()
  })

  it('ignores corrupt or non-object data', () => {
    localStorage.setItem('restockd.query.products', '{bad')
    expect(loadQuery('products')).toBeNull()
    localStorage.setItem('restockd.query.products', '["a"]')
    expect(loadQuery('products')).toBeNull()
    localStorage.setItem('restockd.query.products', '{"stock":1,"site":"a"}')
    expect(loadQuery('products')).toEqual({ site: 'a' })
  })

  it('survives a throwing storage', () => {
    vi.stubGlobal('localStorage', {
      getItem: () => {
        throw new Error('denied')
      },
      setItem: () => {
        throw new Error('denied')
      },
      removeItem: () => {
        throw new Error('denied')
      },
    })
    expect(() => saveQuery('products', { stock: '' })).not.toThrow()
    expect(loadQuery('products')).toBeNull()
  })
})
