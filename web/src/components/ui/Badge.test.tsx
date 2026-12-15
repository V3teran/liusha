import { render, screen } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import { Badge } from './Badge'

describe('Badge', () => {
  it('描边药丸：颜色随所在处的文字色（border-current），自己不带内联配色', () => {
    render(<Badge className="text-text-tertiary">C1</Badge>)
    const el = screen.getByText('C1')
    expect(el.className).toContain('border-current')
    expect(el.getAttribute('style')).toBeNull()
  })
})
