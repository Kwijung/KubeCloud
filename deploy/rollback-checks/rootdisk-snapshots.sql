-- Rows here exist only on the version with root disk snapshots: VMs moved onto a reverted root disk (an older
-- version would look for the first disk) and snapshots of root disks (an older version reads them as volume
-- snapshots of no volume).
SELECT 'vm' AS kind, id FROM virtual_machines
WHERE root_disk_generation > 0 OR revert_disk > 0 OR reverting_to IS NOT NULL
UNION ALL
SELECT 'snapshot', id FROM snapshots WHERE source <> 'volume';
