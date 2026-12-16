# Search from your browser's address bar

Add bapsearch as a custom search engine to send address bar searches to your
own instance. Use these values when your browser asks for the engine details.

| Field | Value |
|---|---|
| Name | `bapsearch` |
| Keyword or shortcut | `bap` |
| Search URL | `https://search.example.com/?q=%s` |

Replace `https://search.example.com` with the address you use to open
bapsearch. For a local instance, use `http://127.0.0.1:8080/?q=%s`. Keep `%s`
in the template so the browser can substitute your search terms. If your
instance requires sign-in, open it and sign in first.

## Firefox

On desktop, open `about:preferences#search`. Under **Additional search engines**
(called **Search Shortcuts** in some versions), choose **Add search engine**
and enter the values above. Select **bapsearch** under **Default Search Engine**.
Manual entry is available from Firefox 140. [Mozilla's setup guide](https://support.mozilla.org/en-US/kb/add-custom-search-engine-firefox)

On Android, tap the search engine icon in the address bar, then open
**Search settings → Default search engine → Add search engine**. Enter the
name and URL, save, then select **bapsearch**. [Firefox for Android help](https://support.mozilla.org/en-US/kb/manage-my-default-search-engines-firefox-android)

## Chrome and Edge on desktop

1. In Chrome, open `chrome://settings/searchEngines`. In Edge, open
   `edge://settings/searchEngines`.
2. Select **Add** in the list of site searches or search engines. Enter the
   name, shortcut and URL above, then save.
3. Open the menu beside **bapsearch** and select **Make default**. If your
   browser or profile only allows a shortcut, type `bap` in the address bar,
   press Tab and enter your query.

[Chrome help](https://support.google.com/chrome/answer/95426?hl=en) · [Edge help](https://support.microsoft.com/en-us/edge/change-your-default-search-engine-in-microsoft-edge)

## Safari

Safari's built-in search settings let you choose from its own list of
providers. Bookmark your bapsearch instance or set it as your homepage for
quick access. [Safari search settings](https://support.apple.com/guide/safari/sfria1042d31/mac)

To check your setup, type a query such as `how to back up a server` directly
into the address bar. bapsearch should open and start the search using your
saved language and cited answer preferences.
