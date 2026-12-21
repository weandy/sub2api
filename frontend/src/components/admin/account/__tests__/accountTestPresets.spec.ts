import { describe, expect, it } from 'vitest'
import {
  CANDY_TEST_PROMPT,
  PELICAN_TEST_PROMPT,
  extractPelicanPreview,
  gradeCandyAnswer
} from '../accountTestPresets'

describe('accountTestPresets', () => {
  describe('gradeCandyAnswer', () => {
    it('accepts exact integer 21 and clean final-line 21', () => {
      expect(gradeCandyAnswer('21')).toEqual({ passed: true, extracted: '21' })
      expect(gradeCandyAnswer('**21**')).toEqual({ passed: true, extracted: '21' })
      expect(gradeCandyAnswer('分析过程略。\n\n最终答案：21')).toEqual({ passed: true, extracted: '21' })
    })

    it('rejects wrong numbers, decimals, and ambiguous answers', () => {
      expect(gradeCandyAnswer('22').passed).toBe(false)
      expect(gradeCandyAnswer('121').passed).toBe(false)
      expect(gradeCandyAnswer('21.0').passed).toBe(false)
      expect(gradeCandyAnswer('21 或 22').passed).toBe(false)
      expect(gradeCandyAnswer('最终答案是 20 和 21').passed).toBe(false)
      expect(gradeCandyAnswer('').passed).toBe(false)
    })
  })

  describe('extractPelicanPreview', () => {
    it('extracts fenced html document and injects strict CSP meta', () => {
      const reply = [
        'Here is the animation:',
        '```html',
        '<!DOCTYPE html><html><head><title>Pelican</title></head><body><svg></svg></body></html>',
        '```'
      ].join('\n')

      const artifact = extractPelicanPreview(reply)
      expect(artifact).not.toBeNull()
      expect(artifact?.kind).toBe('html')
      expect(artifact?.srcdoc).toContain('Content-Security-Policy')
      expect(artifact?.srcdoc).toContain("default-src 'none'")
      expect(artifact?.html).toContain('<svg></svg>')
    })

    it('wraps standalone raw svg into sandboxed html', () => {
      const reply = 'Result:\n<svg viewBox="0 0 100 100"><circle cx="50" cy="50" r="20" /></svg>'
      const artifact = extractPelicanPreview(reply)
      expect(artifact).not.toBeNull()
      expect(artifact?.kind).toBe('svg')
      expect(artifact?.srcdoc).toContain('<!DOCTYPE html>')
      expect(artifact?.srcdoc).toContain('Content-Security-Policy')
      expect(artifact?.srcdoc).toContain('<circle cx="50" cy="50" r="20" />')
    })

    it('returns null when no html or svg exists', () => {
      expect(extractPelicanPreview('Just plain text without markup.')).toBeNull()
    })
  })

  it('exports standard candy and pelican prompts', () => {
    expect(CANDY_TEST_PROMPT).toContain('苹果味')
    expect(CANDY_TEST_PROMPT).toContain('请只输出最终整数答案。')
    expect(PELICAN_TEST_PROMPT).toContain('鹈鹕骑自行车')
    expect(PELICAN_TEST_PROMPT).toContain('```html')
  })
})
