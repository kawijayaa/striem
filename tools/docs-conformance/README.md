# Documentation golden corpus

`golden-docs.json` holds the 330 examples from Microsoft's Kusto query
documentation whose published output v1 reproduced. `internal/engine`'s
`TestDocumentationGoldens` runs them against v2; `docKnown` there lists the
ones that do not match yet.

How it was built (2026-12-11):

1. The docs repository (MicrosoftDocs/dataexplorer-docs) is no longer public,
   so the 642 query pages listed in
   `https://learn.microsoft.com/en-us/kusto/toc.json` were saved as HTML
   (source commit a6bfeb6 of dataexplorer-docs-pr, per the pages' metadata).
2. `python3 -I extract_html.py <pages> > examples.json` found 953 examples
   with an output table. `extract.py` does the same for a markdown checkout.
3. v1's `TestDocumentationExamples` (removed at cutover; see `0f085ca^`)
   passed 330 of them; those are the corpus.

The examples are excerpts of the Microsoft documentation, licensed under
CC BY 4.0 (text) and MIT (code samples).
