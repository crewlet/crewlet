# Voice Dictation

Press the microphone in any box you write in, and talk. What you say is turned into text in your own browser: your voice never leaves your computer. There is nothing to set up, no API key and no vendor account, and it knows dozens of languages.

## How it works

1. The browser opens the microphone and hands its sound to a recognizer that runs inside the page, in a worker of its own.
2. Words show while you speak and may still change; those the recognizer is sure of stay.
3. Accept writes them into the box, and you send them as anything else you wrote. Cancel writes nothing.

The recognizer is [TinyASR](https://github.com/dkaraush/tinyasr), a WebAssembly module with a small model for each group of languages, and Silero's voice detector. The engine only hands out their files, from your own dashboard's address. No route of it takes sound.

**The first use of a language loads it**, 30 to 40 MB for most, and the box shows how far it is. The browser keeps it, so the next dictation starts at once and works while the engine can't be reached.

## Choosing the language

Dictation starts in the first of your browser's languages that it knows. To change it, open the menu beside the microphone and press its last row, such as **Language: German**. The list shows each language under its own name, your browser's first, and finds one by its own or its English name. It says how much a language loads the first time.

The browser remembers your choice for every box. Dictation is in one language at a time.

## What a browser needs

| | |
|---|---|
| Browser | Chrome or Edge 91, Firefox 89, Safari 16.4, or newer |
| Address | `https://`, or `localhost`: a browser gives no page on plain HTTP the microphone |

Where the recognizer can't run, and the browser has speech recognition of its own that works on the device, dictation uses that. A browser's recognition that sends sound to its vendor is never used.

## What it costs

It costs the computer of whoever speaks. Measured with English on a laptop of 2025 (Intel Core Ultra 7 265U), and on its slowest core as a stand-in for an old computer:

| | Laptop | Its slowest core |
|---|---|---|
| Processor while you speak | half a core | 0.6 of a core |
| New words | about every half a second | about every second |
| The last words, when you accept in the middle of a sentence of six seconds | after 1.2 s | after 3 s |
| Memory | about 110 MB for the recognizer, given back two minutes after the last dictation | the same |

It runs beside the page, so typing and scrolling stay smooth. Pause for a moment before you accept, above all after a long sentence or on an old computer: words that are still missing after 1.5 s are left out.

How many words it gets wrong in English, beside the recognizer that ran in the engine before it, on 200 recordings by 55 people:

| | Before | Now |
|---|---|---|
| Clean speech | 2.6% | 2.6% |
| The same, altered to sound like a cheap microphone | 3.2% | 3.3% |
| Conversation in many accents | 22.6% | 13.4% |

The engine's own cost is handing out files: no memory, no processor, and the disk of the languages people asked for.

## Where the files come from

Every file is pinned in the engine (`internal/speech`) with its size and SHA-256, and is used only if they match: the WebAssembly module from TinyASR's repository, the voice detector and the 38 language packs from its [models on Hugging Face](https://huggingface.co/TelegramMessenger/TinyASR), each at a fixed commit. The browser never asks those addresses.

A node looks for a file in this order:

1. In `dictation.recognizer_dir`, where it is set. The node then downloads nothing and offers the languages that are there.
2. Beside the binary, in `<prefix>/share/crewlet/speech`. The container image brings English there.
3. In the data directory, beside `store.path` (`<dir>/speech/`). A file that is nowhere is downloaded there when somebody first asks for its language, from GitHub and Hugging Face.

**For a host with no route to them**, prepare the files on a connected machine and hand them over:

```sh
crewlet speech prepare -dir /srv/crewlet-speech -languages en-US,de,fa   # on a connected machine
# copy /srv/crewlet-speech to the host, then in crewlet.yaml:
#   dictation:
#     recognizer_dir: /srv/crewlet-speech
```

`-languages` takes the recognizer's codes, `en-US` alone when it is left out, and `all` for every one (about 1.4 GB). Languages that share a file come together, such as French and German. `crewlet speech prepare -h` lists the codes.

## Configuration

Both fields are optional, in [Tier A](../getting-started/configuration.md#tier-a):

```yaml
dictation:
  enabled: true          # unset = true; false offers no dictation here
  recognizer_dir: ""     # files you prepared; empty uses the image's and downloads the rest
```

## When it can't be used

The microphone stays in its place and says why:

| What a person reads | Why |
|---|---|
| Dictation is turned off on this server | `dictation.enabled: false` on this node |
| This server could not load its speech files | the node couldn't read, verify or download one; it tries again a minute later |
| Choose the language you speak first | dictation knows none of the browser's languages |

The node's own reasons are on the `viewer` answer as `dictation: {available, reason}`: `disabled` and `files_unavailable`.

The engine's log lines:

| Line | Says |
|---|---|
| `speech_file_fetching`, `speech_file_fetched` | a file is being downloaded into the data directory, and is there |
| `speech_file_unavailable` (`error`) | a file couldn't be read, verified or downloaded: which one and why |
