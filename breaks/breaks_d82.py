"""Of breaks_d81 those whose test wasn't found by its name, and the one that only hung."""
from breaks_d81 import BREAKS as ALL, OWNED
BREAKS = [b for b in ALL if b[5] == OWNED or "this node's clock" in b[0]]
