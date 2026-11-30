# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

project = "vmctl documentation"
author = "vmctl contributors"
extensions = ["myst_parser", "sphinx_copybutton", "sphinxcontrib.mermaid"]
source_suffix = {".md": "markdown"}
root_doc = "index"
html_theme = "pydata_sphinx_theme"
html_title = "vmctl documentation"
html_theme_options = {
    "navigation_depth": 4,
    "show_nav_level": 2,
    "show_toc_level": 2,
    "navbar_center": ["vmctl-navbar.html"],
    "navbar_end": ["theme-switcher"],
    "navbar_persistent": ["search-button"],
    "logo": {"text": "vmctl documentation"},
    "show_prev_next": False,
}
html_show_sourcelink = False
html_logo = "_static/vmctl-logo.png"
html_static_path = ["_static"]
html_extra_path = ["_review_downloads"]
html_css_files = ["vmctl-docs.css"]
templates_path = ["_templates"]
html_sidebars = {"**": ["vmctl-sidebar.html"]}
html_theme_options["secondary_sidebar_items"] = ["page-toc"]
html_theme_options["footer_start"] = []
html_theme_options["footer_end"] = ["theme-version"]

import json
from pathlib import Path
html_context = {"component_navigation": json.loads(
    (Path(__file__).parent / "_navigation.json").read_text()
)}
myst_heading_anchors = 6
myst_enable_extensions = ["colon_fence", "deflist"]
myst_fence_as_directive = ["mermaid"]
exclude_patterns = []

# Pygments' HCL alias is Terraform-specific and misses Packer's source blocks.
from pygments.lexer import inherit
from pygments.lexers.configs import TerraformLexer
from pygments.token import Keyword


class PackerHCLLexer(TerraformLexer):
    tokens = {"root": [(r"\b(?:source|build)\b", Keyword), inherit]}


def setup(app):
    app.add_lexer("hcl", PackerHCLLexer)
