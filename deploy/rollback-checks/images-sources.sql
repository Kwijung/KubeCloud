-- Rows here exist only on the version with image sources: images made from a snapshot or an upload (an older
-- version would download their empty source_url again), installer ISOs (an older version boots them as a
-- disk) and images whose VMs boot with UEFI (an older version boots them with BIOS).
SELECT id, name FROM images
WHERE source_kind <> 'url' OR format <> 'disk' OR firmware <> 'bios';
