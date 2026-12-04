"""把 pdf / xlsx 转成纯文本输出到 stdout（docx 等由 macOS textutil 处理）。

用法: python3 -P -E totext.py <文件路径>
文件来自本机下载目录等，按不可信数据处理：只读、不执行其中任何内容。
"""
import sys


def pdf(path):
    from pypdf import PdfReader

    r = PdfReader(path)
    for page in r.pages[:200]:
        print(page.extract_text() or "")


def xlsx(path):
    from openpyxl import load_workbook

    wb = load_workbook(path, read_only=True, data_only=True)
    for ws in wb.worksheets:
        print(f"## sheet {ws.title}")
        for i, row in enumerate(ws.iter_rows(values_only=True)):
            if i >= 2000:
                print("... (truncated)")
                break
            cells = ["" if v is None else str(v) for v in row]
            if any(cells):
                print("\t".join(cells))


def main():
    path = sys.argv[1]
    low = path.lower()
    if low.endswith(".pdf"):
        pdf(path)
    elif low.endswith(".xlsx") or low.endswith(".xlsm"):
        xlsx(path)
    else:
        sys.exit(f"unsupported: {path}")


if __name__ == "__main__":
    main()
