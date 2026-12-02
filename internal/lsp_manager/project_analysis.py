"""Analyze the invoice fixture's symbols without depending on source formatting."""
import ast
import io
import json
import sys
import tokenize

sources = json.load(sys.stdin)
trees = {}
for file, text in sources.items():
    try:
        trees[file] = ast.parse(text)
    except SyntaxError:
        trees[file] = ast.Module(body=[], type_ignores=[])


def position(file, line, byte_column):
    text = sources[file].splitlines()[line - 1]
    prefix = text.encode("utf-8")[:byte_column].decode("utf-8")
    return {"line": line - 1, "character": len(prefix.encode("utf-16-le")) // 2}


def node_range(file, node):
    return {"start": position(file, node.lineno, node.col_offset),
            "end": position(file, node.end_lineno, node.end_col_offset)}


def name_range(file, node, name):
    start = position(file, node.lineno, node.col_offset)
    return {"start": start, "end": {"line": start["line"], "character": start["character"] + len(name)}}


def imported_module(file, local):
    module = ""
    for node in trees.get(file, ast.Module(body=[], type_ignores=[])).body:
        if isinstance(node, ast.ImportFrom) and node.level == 0:
            for alias in node.names:
                if (alias.asname or alias.name) == local and alias.name == "total":
                    module = node.module
    return module


definitions = {}
for file, tree in trees.items():
    functions = [node for node in tree.body if isinstance(node, (ast.FunctionDef, ast.AsyncFunctionDef)) and node.name == "total"]
    if not functions:
        continue
    function = functions[-1]
    tokens = list(tokenize.generate_tokens(io.StringIO(sources[file]).readline))
    for index, token in enumerate(tokens[:-1]):
        if token.string == "def" and token.start[0] == function.lineno:
            name = tokens[index + 1]
            line = sources[file].splitlines()[name.start[0] - 1]
            column = len(line[:name.start[1]].encode("utf-16-le")) // 2
            definitions[file] = {"start": {"line": name.start[0] - 1, "character": column},
                                 "end": {"line": name.start[0] - 1, "character": column + len(name.string)}}
            break

bindings = {"pricing.py": "pricing", "discounts.py": "discounts",
            "checkout.py": imported_module("checkout.py", "invoice_total"),
            "reports.py": imported_module("reports.py", "total")}
symbols = {}
references = []
for file in ("pricing.py", "discounts.py", "checkout.py", "reports.py"):
    tree = trees.get(file)
    if tree is None:
        continue
    local = "invoice_total" if file == "checkout.py" else "total"
    ranges = []
    if file in definitions:
        ranges.append(definitions[file])
    for node in ast.walk(tree):
        if isinstance(node, ast.ImportFrom) and node.module in ("pricing", "discounts") and node.level == 0:
            for alias in node.names:
                if alias.name == "total":
                    ranges.append(name_range(file, alias, "total"))
        elif isinstance(node, ast.Name) and node.id == local and isinstance(node.ctx, ast.Load):
            ranges.append(node_range(file, node))
    ranges.sort(key=lambda value: (value["start"]["line"], value["start"]["character"]))
    symbols[file] = ranges
    if bindings.get(file) == "pricing":
        references.extend({"file": file, "range": value} for value in ranges)

price_api = False
for node in trees.get("pricing.py", ast.Module(body=[], type_ignores=[])).body:
    if isinstance(node, ast.FunctionDef) and node.name == "total":
        price_api = isinstance(node.returns, ast.Name) and node.returns.id == "Price" or isinstance(node.returns, ast.Constant) and node.returns.value == "Price"

diagnostics = {}
if price_api:
    for file, function_name, local in (("checkout.py", "checkout_total", "invoice_total"),
                                       ("reports.py", "report_total", "total")):
        tree = trees.get(file)
        if tree is None or imported_module(file, local) != "pricing":
            continue
        issues = []
        for function in tree.body:
            if not isinstance(function, ast.FunctionDef) or function.name != function_name:
                continue
            values = {}

            def is_price(value):
                return (isinstance(value, ast.Call) and isinstance(value.func, ast.Name) and value.func.id == local
                        or isinstance(value, ast.Name) and values.get(value.id, False))

            returns_int = (isinstance(function.returns, ast.Name) and function.returns.id == "int"
                           or isinstance(function.returns, ast.Constant) and function.returns.value == "int")
            for node in ast.walk(function):
                if isinstance(node, ast.Assign):
                    for target in node.targets:
                        if isinstance(target, ast.Name):
                            values[target.id] = is_price(node.value)
                elif isinstance(node, ast.AnnAssign) and isinstance(node.target, ast.Name):
                    values[node.target.id] = is_price(node.value)
                elif isinstance(node, ast.Return) and returns_int and is_price(node.value):
                    issues.append({"range": node_range(file, node.value), "severity": 1,
                                   "message": "Type Price is not assignable to return type int"})
                elif (isinstance(node, ast.BinOp) and isinstance(node.op, ast.Add)
                      and is_price(node.left) and is_price(node.right)):
                    issues.append({"range": node_range(file, node), "severity": 1,
                                   "message": "Operator + not supported for types Price and Price"})
        diagnostics[file] = issues

json.dump({"definitions": definitions, "bindings": bindings, "symbols": symbols,
           "references": references, "diagnostics": diagnostics}, sys.stdout)
