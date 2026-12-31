package executor

import "fmt"

// saidShell defines crsaid, which bounds what a script passes on of a program's
// error stream, read on stdin: `crsaid end N N+1` its last N bytes, `crsaid start N
// N+1` its first ([saidEnd], [saidStart]).
//
// THE CUT FALLS BETWEEN TWO WORDS: the word that the bytes would end within is left
// out whole, so nothing is shown in half. The byte past the bound says whether there
// is one. A text within the bound is as it was, and where one word is all there is,
// a line says that it was left out. NUL bytes go first, which no shell's variable
// holds, and everything is read as bytes, since a Mac's tr refuses what is no text.
const saidShell = `crsaid() { (
  LC_ALL=C; export LC_ALL; cs=$(printf ' \n\t\r')
  if [ "$1" = end ]; then ct=$(tr -d '\000' | tail -c "$3"; echo .); else ct=$(tr -d '\000' | head -c "$3"; echo .); fi
  ct=${ct%.}
  if [ -n "$(printf '%s' "$ct" | tail -c "+$3" | tr '\n' .)" ]; then
    if [ "$1" = end ]; then cw=${ct%%["$cs"]*}; if [ -n "$cw" ]; then ct=${ct#"$cw"}; else ct=${ct#?}; fi
    else cw=${ct##*["$cs"]}; if [ -n "$cw" ]; then ct=${ct%"$cw"}; else ct=${ct%?}; fi; fi
    case $ct in *[!"$cs"]*) ;; *) printf '(a word of more than %s bytes was left out)\n' "$2"; exit 0 ;; esac
  fi
  printf '%s' "$ct"
); }
`

// saidEnd is the filter that keeps the last n bytes of what a program said, less the
// word they begin within ([saidShell]).
func saidEnd(n int) string { return fmt.Sprintf("crsaid end %d %d", n, n+1) }

// saidStart is the filter that keeps its first n bytes, less the word they end within.
func saidStart(n int) string { return fmt.Sprintf("crsaid start %d %d", n, n+1) }
