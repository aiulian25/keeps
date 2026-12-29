-- Joining an item could leave earlier items indexed under the old seller.
-- Repair only stale seller text, even if the joining item has since been purged.
UPDATE items_search
SET seller = p.seller
FROM items AS i JOIN purchases AS p ON p.id = i.purchase_id AND p.household_id = i.household_id
WHERE items_search.rowid = i.id
  AND i.deleted_at IS NULL
  AND items_search.seller IS NOT p.seller;
