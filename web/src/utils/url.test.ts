import { describe, expect, it } from 'vitest'
import { safeDeepLink, safeHttpUrl } from './url'

describe('url protocol sanitization', () => {
  it('allows http and https urls only for safeHttpUrl', () => {
    expect(safeHttpUrl('https://www.dmit.io/viewinvoice.php?id=1')).toBe('https://www.dmit.io/viewinvoice.php?id=1')
    expect(safeHttpUrl('http://example.com/pay')).toBe('http://example.com/pay')
    expect(safeHttpUrl('javascript:alert(1)')).toBe('')
    expect(safeHttpUrl('data:text/html,<script>alert(1)</script>')).toBe('')
    expect(safeHttpUrl('alipays://platformapi/startapp')).toBe('')
  })

  it('allows alipays and http(s) for safeDeepLink and blocks xss schemes', () => {
    expect(safeDeepLink('alipays://platformapi/startapp?saId=10000007')).toBe('alipays://platformapi/startapp?saId=10000007')
    expect(safeDeepLink('https://qr.alipay.com/bax123')).toBe('https://qr.alipay.com/bax123')
    expect(safeDeepLink('javascript:alert(1)')).toBe('')
    expect(safeDeepLink('alipays://bad\nline')).toBe('')
  })
})
