// Prove di formatta() fuori dal browser, lanciate da formato_test.go con jsc.
const s = readFile("app.js"), b = s.slice(s.indexOf("function inLinea"), s.indexOf("const quanti"));
const h = (t, a, ...k) => ({ tagName: t.split(".")[0].toUpperCase(), childNodes: k.flat().filter(x => x != null), append(...n) { this.childNodes.push(...n); } });
const mostra = n => typeof n === "string" ? n : `<${n.tagName}>${n.childNodes.map(mostra).join("")}</>`;
const formatta = new Function("h", b + ";return formatta")(h);
const attesi = [
  ["2 * 3 * 4 *ok* a_b_c", "<P>2 * 3 * 4 <EM>ok</> a_b_c</>"],
  ["<img src=x> [a](javascript:x)", "<P><img src=x> [a](javascript:x)</>"],
  ["1. a\n   - b\n2. d", "<OL><LI>a<UL><LI>b</></></><LI>d</></>"],
  ["```npm i x```\ndopo **b**", "<P><CODE>npm i x</>\ndopo <STRONG>b</></>"],
  ["## Introduzione a C#", "<H4>Introduzione a C#</>"],
  ["|a|b|\n|-|-|\n|ps \\| grep|cerca|\n|x|y|z|", "<DIV><TABLE><THEAD><TR><TH>a</><TH>b</></></><TBODY><TR><TD>ps | grep</><TD>cerca</></><TR><TD>x</><TD>y | z</></></></></>"],
  ["```markdown\n# T\n```bash\nls\n```\nfine\n```\n", "<H3>T</><PRE>ls</><P>fine</>"],
  ["```markdown\n# T\n```\nSalva, poi:\n```bash\nls\n```", "<PRE># T</><P>Salva, poi:</><PRE>ls</>"],
];
for (const [x, y] of attesi) { const z = formatta(x).map(mostra).join(""); if (z !== y) print(`ERRORE ${JSON.stringify(x)}\n  ${z}\n  ${y}`); }
// Un modello che si ripete non deve bloccare la pagina.
for (const x of ["|" + " ".repeat(40000) + "x", "`".repeat(40000) + "x".repeat(40000), "- ".repeat(10000), ("`".repeat(4900) + "\n").repeat(8), (">".repeat(2000) + "\n").repeat(20)]) {
  const t = Date.now(); formatta(x); if (Date.now() - t > 1500) print("LENTO", x.slice(0, 10), Date.now() - t);
}
// Colonne che non corrispondono: solo quelle righe restano come sono scritte.
if (formatta("# T\n\na|b|c\n-|-\nx|y\n\n- z").map(mostra).join("") !== "<H3>T</><P>a|b|c\n-|-\nx|y</><UL><LI>z</></>") print("ERRORE tabella irregolare", formatta("# T\n\na|b|c\n-|-\nx|y\n\n- z").map(mostra).join(""));
for (const x of ["a|b\n-|-\n" + "1|2\n".repeat(2500)]) {
  if (formatta(x).map(mostra).join("") !== "<P>" + x + "</>") print("ERRORE limite tabella");
}
if (formatta("a|b\n-|-\n" + "1|2\n".repeat(2499))[0].tagName !== "DIV") print("ERRORE tabella da 5000 celle");
print("fatto");
