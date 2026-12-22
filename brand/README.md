# Brand

The wave is the change declared in Git. The base is the app that runs. The circle is the continuous comparison between the two.

## Logo

| File in `logo/` | Use it for |
| --- | --- |
| `nori-logo-*` | The interface |
| `nori-signature-*` | Presenting Nori where the banner does not fit. It carries the motto, "Stability in motion." |
| `nori-light`, `nori-dark` | The symbol alone, where the logo does not fit |
| `nori-*-small` | The symbol at 32 px or less. Its wave is more open |
| `nori-mono` | The symbol in one color, inline in the page, where it takes `currentColor` |

`light` and `dark` name the background that the file goes on, not the color of the file.

- Keep the proportions.
- Leave at least 1/4 of the diameter of the circle free on every side.
- In a sidebar, show the symbol at 24 or 32 px.
- When space is short, drop the motto first, and then the name.
- Each copy of an inline SVG needs an `id` of its own for the mask, also where the mask is used. Two equal ones on a page clash.

## Banner

`banner/` holds the image at the top of the README, for a `light` and a `dark` background. It shows the name and the motto, so do not repeat the name in a heading next to it. It has no other text, so every language uses the same one.

## Colors

`tokens.css` holds the colors, under the names that shadcn/ui reads. The light theme is the default, and the class `dark` on `<html>` turns on the dark one.

| Token | Light | Dark |
| --- | --- | --- |
| `--primary` | `#a33f12`, terracotta | `#ffb48c`, peach |
| `--primary-foreground` | `#ffffff` | `#101319`, graphite |
| `--background` | `#ffffff` | `#101319`, graphite |
| `--foreground` | `#171d27` | `#f1f3f6` |
| `--muted-foreground` | `#505e72` | `#abb6c6` |

Never use `--primary` or the symbol to show whether an app is healthy.

## Favicon

Copy `favicon/` to the public root of the site, and add this to the `<head>`:

```html
<link rel="icon" href="/favicon.ico" sizes="16x16 32x32 48x48">
<link rel="icon" href="/favicon.svg" type="image/svg+xml" sizes="any">
```

`favicon.svg` follows the theme of the browser, which can differ from the one chosen in the interface. The `.ico` and `.png` files are always peach and graphite.
