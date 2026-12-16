import { test } from 'node:test';
import assert from 'node:assert/strict';
import { render, citationNumbers, escapeHTML } from './markdown.js';

const sources = {
  1: { url: 'https://a.example/x', title: 'A <title>' },
  2: { url: 'https://b.example/y', title: 'B' },
  3: { url: 'https://c.example/z', title: 'C' },
};

test('HTML in the text is escaped, never interpreted', () => {
  const html = render('<script>alert(1)</script> <img src=x onerror=alert(1)> & "q"', sources);
  assert.ok(!html.includes('<script>'));
  assert.ok(!html.includes('<img'));
  assert.ok(html.includes('&lt;script&gt;'));
  assert.ok(html.includes('&amp;'));
});

test('links keep only http(s) URLs and cannot break out of the attribute', () => {
  assert.ok(!render('[x](javascript:alert(1))').includes('href'));
  const html = render('[x](https://e.example/a"onmouseover="alert(1))');
  assert.ok(!html.includes('" onmouseover') && !html.includes('"onmouseover'));
  const ok = render('voir [la page](https://e.example/a_b_c) ici');
  assert.ok(ok.includes('href="https://e.example/a_b_c"'), ok); // no <em> inside the URL
  assert.ok(ok.includes('rel="noopener noreferrer"'));
});

test('citations link to their sources, groups and ranges included', () => {
  const html = render('Tour [1]. Mur [1, 2]. Tout [1-3]. Point [2; 3].', sources);
  assert.equal((html.match(/class="cite"/g) || []).length, 1 + 2 + 3 + 2);
  assert.ok(html.includes('data-n="3" href="#source-3"'));
  assert.ok(html.includes('title="A &lt;title&gt;"'));
});

test('a citation of a source that does not exist is marked invalid', () => {
  const html = render('Faux [7].', sources);
  assert.ok(html.includes('class="cite invalid"'));
  assert.ok(!html.includes('href="#source-7"'));
});

test('translated citation tooltips stay escaped in quoted text', () => {
  const html = render('> Missing [7].', sources, (n) => `Source "${n}" <introuvable>`);
  assert.ok(html.includes('title="Source &quot;7&quot; &lt;introuvable&gt;"'));
});

test('citationNumbers', () => {
  assert.deepEqual(citationNumbers('1, 2'), [1, 2]);
  assert.deepEqual(citationNumbers('2-4'), [2, 3, 4]);
  assert.deepEqual(citationNumbers('1; 3'), [1, 3]);
  assert.equal(citationNumbers('4-2'), null);
  assert.equal(citationNumbers('1-99'), null);
  assert.equal(citationNumbers('note'), null);
});

test('blocks: headings, lists, code, quotes, tables, paragraphs', () => {
  const html = render(
    '# Titre\n\nUn **gras** et un *italique*, `code <b>`.\nSuite.\n\n- un\n- deux\n  suite\n\n1. a\n2. b\n\n> cité\n\n```\nx < y\n```\n\n| a | b |\n|---|---|\n| 1 | 2 |',
  );
  assert.ok(html.includes('<h3>Titre</h3>'));
  assert.ok(html.includes('<strong>gras</strong>') && html.includes('<em>italique</em>'));
  assert.ok(html.includes('<code>code &lt;b&gt;</code>'));
  assert.ok(html.includes('Suite.') && html.includes('<br>'));
  assert.ok(html.includes('<ul><li>un</li><li>deux suite</li></ul>'));
  assert.ok(html.includes('<ol><li>a</li><li>b</li></ol>'));
  assert.ok(html.includes('<blockquote><p>cité</p></blockquote>'));
  assert.ok(html.includes('<pre><code>x &lt; y</code></pre>'));
  assert.ok(html.includes('<th>a</th>') && html.includes('<td>2</td>'));
});

test('half-streamed constructs stay text until they close', () => {
  assert.ok(render('un **début').includes('**début'));
  assert.ok(render('```\ncode en cours').includes('<pre><code>code en cours</code></pre>'));
});

test('snake_case words are not italic', () => {
  assert.ok(!render('une variable max_tokens_count ici').includes('<em>'));
});

test('escapeHTML', () => {
  assert.equal(escapeHTML(`<a href="x">'&'</a>`), '&lt;a href=&quot;x&quot;&gt;&#39;&amp;&#39;&lt;/a&gt;');
});
