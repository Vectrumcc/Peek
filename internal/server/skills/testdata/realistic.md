---
name: pdf-tools
description: Extract text and tables from PDF files, fill forms, merge documents. Use when working with PDFs or when the user mentions forms: fill them in.
license: Proprietary. LICENSE.txt has complete terms
---

# PDF processing

## Quick start

Use `pdfplumber` for text extraction:

```python
import pdfplumber
with pdfplumber.open("file.pdf") as pdf:
    print(pdf.pages[0].extract_text())
```
