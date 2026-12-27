import { render, screen } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import { KindLabel } from './KindLabel'

describe('KindLabel', () => {
  it('内部函数与外部 CLI 各给一个文字标注', () => {
    render(<KindLabel kind="function" />)
    expect(screen.getByText('内部工具')).toBeTruthy()
  })

  it('外部 CLI 标注「外部工具」', () => {
    render(<KindLabel kind="cli" />)
    expect(screen.getByText('外部工具')).toBeTruthy()
  })
})
