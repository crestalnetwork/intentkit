import ReactMarkdown, { type Options } from "react-markdown";
import rehypeHighlight from "rehype-highlight";
import bash from "highlight.js/lib/languages/bash";
import css from "highlight.js/lib/languages/css";
import diff from "highlight.js/lib/languages/diff";
import dockerfile from "highlight.js/lib/languages/dockerfile";
import go from "highlight.js/lib/languages/go";
import ini from "highlight.js/lib/languages/ini";
import java from "highlight.js/lib/languages/java";
import javascript from "highlight.js/lib/languages/javascript";
import json from "highlight.js/lib/languages/json";
import markdown from "highlight.js/lib/languages/markdown";
import python from "highlight.js/lib/languages/python";
import rust from "highlight.js/lib/languages/rust";
import sql from "highlight.js/lib/languages/sql";
import typescript from "highlight.js/lib/languages/typescript";
import xml from "highlight.js/lib/languages/xml";
import yaml from "highlight.js/lib/languages/yaml";

// Syntax highlighting for fenced code that names its language (aliases such
// as `py`, `tsx` or `sh` included); other blocks stay plain. Colors come from
// the github-dark theme imported in globals.css. A curated set keeps the
// bundle small.
const rehypePlugins: Options["rehypePlugins"] = [
  [
    rehypeHighlight,
    {
      detect: false,
      // LLMs often fence shell commands as `shell`.
      aliases: { bash: ["shell"] },
      plainText: ["text", "plain", "txt", "log", "output"],
      languages: {
        bash,
        css,
        diff,
        dockerfile,
        go,
        ini,
        java,
        javascript,
        json,
        markdown,
        python,
        rust,
        sql,
        typescript,
        xml,
        yaml,
      },
    },
  ],
];

// react-markdown with syntax highlighting; MarkdownRenderer loads it lazily.
export default function MarkdownCore(props: Options) {
  return <ReactMarkdown {...props} rehypePlugins={rehypePlugins} />;
}
