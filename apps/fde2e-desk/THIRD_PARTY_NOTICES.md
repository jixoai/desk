# Third-party notices — fde2e desk native app

This app vendors NSH-Solid-Glass as a git submodule at `third_party/nsh-solid-glass`
(pinned `sg-v1.6.0`) and consumes its public `src/sg/index` layer. The submodule's
`LICENSE` and `NOTICE` files are authoritative. `scripts/install-app.sh` copies this
file plus the submodule `LICENSE`/`NOTICE` into the built `.app` under
`Contents/Resources/licenses/`, re-signs the bundle, verifies the signature, and
fails if any notice is missing.

## NSH-Solid-Glass

- Repository: https://github.com/jixoai/nsh-solid-glass
- Tag: `sg-v1.6.0`
- License: MIT (Copyright (c) 2026 jixoai)

```text
MIT License

Copyright (c) 2026 jixoai

Permission is hereby granted, free of charge, to any person obtaining a copy
of this software and associated documentation files (the "Software"), to deal
in the Software without restriction, including without limitation the rights
to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
copies of the Software, and to permit persons to whom the Software is
furnished to do so, subject to the following conditions:

The above copyright notice and this permission notice shall be included in all
copies or substantial portions of the Software.

THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE
SOFTWARE.
```

## Solid Glass theme

- Upstream theme: https://github.com/deeplethe/solid-glass
- License: MIT (Copyright (c) 2026 DeepLethe)
- Pinned commit and CSS hash: `third_party/nsh-solid-glass/theme/solid-glass.lock.json`

The app's `theme.solid-glass.json` is an unmodified copy of the vendored
`third_party/nsh-solid-glass/theme/solid-glass.json`; a Node test enforces byte equality.

The bundled `nsh-solid-glass-NOTICE` also carries NSH-Solid-Glass's own upstream
attributions, including its Solid Glass theme source, shadcn/ui AI Elements
inspiration, and ReactBits-inspired effects. The full upstream theme license text
is reproduced here:

```text
MIT License

Copyright (c) 2026 DeepLethe

Permission is hereby granted, free of charge, to any person obtaining a copy
of this software and associated documentation files (the "Software"), to deal
in the Software without restriction, including without limitation the rights
to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
copies of the Software, and to permit persons to whom the Software is
furnished to do so, subject to the following conditions:

The above copyright notice and this permission notice shall be included in all
copies or substantial portions of the Software.

THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE
SOFTWARE.
```
