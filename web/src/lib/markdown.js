// A small Markdown renderer for streamed answers.
//
// Safe by construction: every piece of text is HTML-escaped first, and the
// only tags in the output are the ones this file writes. Links keep only
// http(s) URLs. It is re-run on the whole text at each streamed piece, so a
// construct left open mid-stream (an unclosed ** or ```) simply shows as
// text, or as code, until it closes.
//
// Citations follow the generator's prompt: [1], [1, 2], [2-4], [1; 3]. Each
// number becomes a link to its source when the source exists, and is marked
// invalid otherwise.

const escapes = { '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' };

export function escapeHTML(text) {
  return text.replace(/[&<>"']/g, (c) => escapes[c]);
}

// citationNumbers parses the inside of a [...] group into source numbers, or
// returns null when it is not a citation group. Ranges must ascend and stay
// short, as in the server's agent.Cited.
export function citationNumbers(inside) {
  if (!/^\s*\d+(\s*[-–,;]\s*\d+)*\s*$/.test(inside)) return null;
  const numbers = [];
  for (const part of inside.split(/[,;]/)) {
    const range = part.split(/[-–]/).map((s) => parseInt(s.trim(), 10));
    if (range.length === 1) {
      numbers.push(range[0]);
    } else if (range.length === 2 && range[0] <= range[1] && range[1] - range[0] <= 20) {
      for (let n = range[0]; n <= range[1]; n++) numbers.push(n);
    } else {
      return null;
    }
  }
  return numbers;
}

// inline renders one line or paragraph of inline Markdown. sources maps a
// citation number to its source ({url, title}); citations are rendered as
// <a class="cite" data-n="N">.
function inline(text, sources, missingSource) {
  const held = [];
  const hold = (html) => {
    held.push(html);
    return `\u0000${held.length - 1}\u0000`;
  };
  // Code spans first: nothing inside them is Markdown.
  let out = text.replace(/`([^`]+)`/g, (_, code) => hold(`<code>${escapeHTML(code)}</code>`));
  // Links, before citations: [text](url).
  out = out.replace(/\[([^\]]+)\]\((https?:\/\/[^\s)]+)\)/g, (_, label, url) =>
    hold(`<a href="${escapeHTML(url)}" target="_blank" rel="noopener noreferrer">${escapeHTML(label)}</a>`),
  );
  out = out.replace(/\[([^\]]+)\]/g, (whole, inside) => {
    const numbers = citationNumbers(inside);
    if (!numbers) return whole;
    const links = numbers.map((n) => {
      const source = sources && sources[n];
      if (!source) return `<span class="cite invalid" title="${escapeHTML(missingSource(n))}">${n}</span>`;
      const title = escapeHTML(source.title || source.url || '');
      return `<a class="cite" data-n="${n}" href="#source-${n}" title="${title}">${n}</a>`;
    });
    return hold(`<span class="cites">[${links.join(', ')}]</span>`);
  });
  out = escapeHTML(out);
  out = out
    .replace(/\*\*(?=\S)([^*]*?\S)\*\*/g, '<strong>$1</strong>')
    .replace(/__(?=\S)([^_]*?\S)__/g, '<strong>$1</strong>')
    .replace(/(^|[^*\w])\*(?=\S)([^*]*?\S)\*(?![*\w])/g, '$1<em>$2</em>')
    .replace(/(^|[^_\w])_(?=\S)([^_]*?\S)_(?![_\w])/g, '$1<em>$2</em>')
    .replace(/~~(?=\S)([^~]*?\S)~~/g, '<del>$1</del>');
  // The placeholders survive escaping untouched (no escaped character in
  // them).
  return out.replace(/\u0000(\d+)\u0000/g, (_, i) => held[Number(i)]);
}

const patterns = {
  fence: /^\s*(```|~~~)/,
  heading: /^(#{1,6})\s+(.*?)\s*#*\s*$/,
  rule: /^\s*([-*_])(\s*\1){2,}\s*$/,
  bullet: /^(\s*)[-*+]\s+(.*)$/,
  ordered: /^(\s*)(\d+)[.)]\s+(.*)$/,
  quote: /^\s*>\s?(.*)$/,
  tableSep: /^\s*\|?\s*:?-{2,}:?\s*(\|\s*:?-{2,}:?\s*)*\|?\s*$/,
};

function splitRow(line) {
  let row = line.trim();
  if (row.startsWith('|')) row = row.slice(1);
  if (row.endsWith('|')) row = row.slice(0, -1);
  return row.split('|').map((cell) => cell.trim());
}

// render turns Markdown into safe HTML.
export function render(text, sources, missingSource = (n) => `No source ${n}`) {
  const lines = text.replace(/\r\n?/g, '\n').split('\n');
  const out = [];
  let paragraph = [];
  const flush = () => {
    if (paragraph.length) {
      out.push(`<p>${paragraph.map((l) => inline(l, sources, missingSource)).join('<br>')}</p>`);
      paragraph = [];
    }
  };
  for (let i = 0; i < lines.length; i++) {
    const line = lines[i];
    if (patterns.fence.test(line)) {
      flush();
      const marker = line.trim().slice(0, 3);
      const code = [];
      i++;
      while (i < lines.length && !lines[i].trim().startsWith(marker)) code.push(lines[i++]);
      out.push(`<pre><code>${escapeHTML(code.join('\n'))}</code></pre>`);
      continue;
    }
    if (line.trim() === '') {
      flush();
      continue;
    }
    let m;
    if ((m = line.match(patterns.heading))) {
      flush();
      // Answers are inside a page: their headings start at level 3.
      const level = Math.min(6, m[1].length + 2);
      out.push(`<h${level}>${inline(m[2], sources, missingSource)}</h${level}>`);
      continue;
    }
    if (patterns.rule.test(line) && !patterns.bullet.test(line)) {
      flush();
      out.push('<hr>');
      continue;
    }
    if (line.includes('|') && i + 1 < lines.length && patterns.tableSep.test(lines[i + 1])) {
      flush();
      const head = splitRow(line);
      i += 2;
      const rows = [];
      while (i < lines.length && lines[i].includes('|') && lines[i].trim() !== '') rows.push(splitRow(lines[i++]));
      i--;
      const cells = (row, tag) => row.map((c) => `<${tag}>${inline(c, sources, missingSource)}</${tag}>`).join('');
      out.push(
        `<table><thead><tr>${cells(head, 'th')}</tr></thead><tbody>${rows
          .map((r) => `<tr>${cells(r, 'td')}</tr>`)
          .join('')}</tbody></table>`,
      );
      continue;
    }
    if (patterns.bullet.test(line) || patterns.ordered.test(line)) {
      flush();
      const ordered = !patterns.bullet.test(line);
      const items = [];
      while (i < lines.length) {
        const item = lines[i].match(ordered ? patterns.ordered : patterns.bullet);
        if (item) {
          items.push(item[ordered ? 3 : 2]);
        } else if (lines[i].trim() !== '' && /^\s+\S/.test(lines[i]) && items.length) {
          items[items.length - 1] += ' ' + lines[i].trim(); // continuation line
        } else {
          break;
        }
        i++;
      }
      i--;
      const tag = ordered ? 'ol' : 'ul';
      out.push(`<${tag}>${items.map((it) => `<li>${inline(it, sources, missingSource)}</li>`).join('')}</${tag}>`);
      continue;
    }
    if (patterns.quote.test(line)) {
      flush();
      const quoted = [];
      while (i < lines.length && (m = lines[i].match(patterns.quote))) {
        quoted.push(m[1]);
        i++;
      }
      i--;
      out.push(`<blockquote>${render(quoted.join('\n'), sources, missingSource)}</blockquote>`);
      continue;
    }
    paragraph.push(line.trim());
  }
  flush();
  return out.join('\n');
}
