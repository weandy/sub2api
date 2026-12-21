export type AccountTestPromptPreset = 'custom' | 'candy' | 'pelican'

export interface CandyGradeResult {
  passed: boolean
  extracted: string
}

export interface PelicanPreviewArtifact {
  html: string
  srcdoc: string
  kind: 'html' | 'svg'
}

export const CANDY_TEST_PROMPT = `不使用任何外部工具回答以下问题：

在一个黑色的袋子里放有三种口味的糖果，每种糖果有两种不同的形状（圆形和五角星形，不同的形状靠手感可以分辨）。现已知不同口味的糖和不同形状的数量统计如下表。参赛者需要在活动前决定摸出的糖果数目，那么，最少取出多少个糖果才能保证手中同时拥有不同形状的苹果味和桃子味的糖？（同时手中有圆形苹果味匹配五角星桃子味糖果，或者有圆形桃子味匹配五角星苹果味糖果都满足要求）

        苹果味  桃子味  西瓜味
圆形       7      9      8
五角星形   7      6      4

请只输出最终整数答案。`

export const PELICAN_TEST_PROMPT = `不使用任何工具，也不要创建或修改文件，直接在回复中完成以下任务：

创建一个完整的 HTML 文件，使用内联 SVG 绘制一个鹈鹕骑自行车的 2D 动画，不要使用任何外部图片、脚本或字体资源。

请在一个 \`\`\`html 代码块中给出完整的 HTML 文件。`

const candyAmbiguousNumberRe = /\b\d+\s*(?:或|或者|\/|or|,|、)\s*\d+\b/i
const candyDecimal21Re = /\b21\.\d+|\.\d*21\b/
const candyNumberTokenRe = /\d+(?:\.\d+)?/g

const fencedCodeBlockRe = /```(?:html|svg|xml)?\s*\r?\n([\s\S]*?)```/gi
const rawHtmlDocumentRe = /(?:<!doctype\s+html\b[\s\S]*?<\/html>|<html\b[^>]*>[\s\S]*?<\/html>)/i
const rawSvgBlockRe = /<svg\b[^>]*>[\s\S]*?<\/svg>/i

const SANDBOX_CSP_META = `<meta http-equiv="Content-Security-Policy" content="default-src 'none'; style-src 'unsafe-inline'; script-src 'unsafe-inline'; img-src data: blob:; font-src data:;">`

export function getPresetPrompt(preset: AccountTestPromptPreset): string {
  if (preset === 'candy') return CANDY_TEST_PROMPT
  if (preset === 'pelican') return PELICAN_TEST_PROMPT
  return ''
}

export function isCandyPrompt(prompt: string): boolean {
  const trimmed = prompt.trim()
  if (!trimmed) return false
  return trimmed === CANDY_TEST_PROMPT || (trimmed.includes('苹果味') && trimmed.includes('桃子味') && trimmed.includes('五角星形'))
}

export function isPelicanPrompt(prompt: string): boolean {
  const trimmed = prompt.trim()
  if (!trimmed) return false
  return trimmed === PELICAN_TEST_PROMPT || (trimmed.includes('鹈鹕') && trimmed.includes('SVG'))
}

/**
 * Strictly grades the Candy logic puzzle answer (must resolve to integer 21).
 * Matches upstream-ops intelligence/detector_candy.go GradeCandyAnswer.
 */
export function gradeCandyAnswer(answer: string): CandyGradeResult {
  const trimmed = answer.trim()
  if (!trimmed) {
    return { passed: false, extracted: '' }
  }

  const direct = trimmed.replace(/^[\s*_`]+|[\s*_`]+$/g, '')
  if (direct === '21') {
    return { passed: true, extracted: '21' }
  }

  const lines = trimmed
    .split(/\r?\n/)
    .map((line) => line.trim())
    .filter((line) => line.length > 0)
  const lastLine = lines.length > 0 ? lines[lines.length - 1] : ''
  const lastLineMatches = lastLine.match(candyNumberTokenRe) ?? []
  const extracted = lastLineMatches.join(', ')

  if (candyAmbiguousNumberRe.test(trimmed) || candyDecimal21Re.test(trimmed)) {
    return { passed: false, extracted }
  }

  if (!lastLine) {
    return { passed: false, extracted: '' }
  }

  if (candyAmbiguousNumberRe.test(lastLine) || candyDecimal21Re.test(lastLine)) {
    return { passed: false, extracted }
  }

  if (lastLineMatches.length === 1 && lastLineMatches[0] === '21') {
    return { passed: true, extracted: '21' }
  }

  return { passed: false, extracted }
}

function wrapRawSvgAsHtml(svgMarkup: string): string {
  return `<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<style>
  html, body {
    margin: 0;
    padding: 0;
    width: 100%;
    height: 100%;
    display: flex;
    align-items: center;
    justify-content: center;
    background: #f8fafc;
    overflow: hidden;
  }
  svg {
    max-width: 100%;
    max-height: 100%;
    width: auto;
    height: auto;
  }
</style>
</head>
<body>
${svgMarkup}
</body>
</html>`
}

export function buildSandboxedPelicanSrcdoc(html: string): string {
  const trimmed = html.trim()
  if (!trimmed) return ''

  const hasHeadOpen = /<head\b[^>]*>/i.test(trimmed)
  if (hasHeadOpen) {
    return trimmed.replace(/<head\b[^>]*>/i, (match) => `${match}\n${SANDBOX_CSP_META}`)
  }

  const hasHtmlOpen = /<html\b[^>]*>/i.test(trimmed)
  if (hasHtmlOpen) {
    return trimmed.replace(/<html\b[^>]*>/i, (match) => `${match}\n<head>${SANDBOX_CSP_META}</head>`)
  }

  return `<!DOCTYPE html><html><head><meta charset="utf-8">${SANDBOX_CSP_META}</head><body>${trimmed}</body></html>`
}

export function extractPelicanPreview(content: string): PelicanPreviewArtifact | null {
  const trimmed = content.trim()
  if (!trimmed) return null

  fencedCodeBlockRe.lastIndex = 0
  let match: RegExpExecArray | null = fencedCodeBlockRe.exec(trimmed)
  while (match !== null) {
    const candidate = (match[1] ?? '').trim()
    if (candidate) {
      const lower = candidate.toLowerCase()
      if (lower.includes('<!doctype') || lower.includes('<html')) {
        return {
          html: candidate,
          srcdoc: buildSandboxedPelicanSrcdoc(candidate),
          kind: 'html'
        }
      }
      if (lower.includes('<svg')) {
        const wrapped = wrapRawSvgAsHtml(candidate)
        return {
          html: candidate,
          srcdoc: buildSandboxedPelicanSrcdoc(wrapped),
          kind: 'svg'
        }
      }
    }
    match = fencedCodeBlockRe.exec(trimmed)
  }

  const htmlDocMatch = trimmed.match(rawHtmlDocumentRe)
  if (htmlDocMatch && htmlDocMatch[0]) {
    const html = htmlDocMatch[0].trim()
    return {
      html,
      srcdoc: buildSandboxedPelicanSrcdoc(html),
      kind: 'html'
    }
  }

  const svgMatch = trimmed.match(rawSvgBlockRe)
  if (svgMatch && svgMatch[0]) {
    const svg = svgMatch[0].trim()
    return {
      html: svg,
      srcdoc: buildSandboxedPelicanSrcdoc(wrapRawSvgAsHtml(svg)),
      kind: 'svg'
    }
  }

  return null
}
