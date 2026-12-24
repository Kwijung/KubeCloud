-- Volumes an API without snapshot reverts would mishandle: it names a volume's disk <id>-volume only, so a
-- volume reverted onto another disk, one being reverted, or one with a left-over revert disk would show as
-- missing, attach a missing disk, or leave a disk behind when deleted.
SELECT id, name, disk_generation, revert_disk, reverting_to FROM volumes
WHERE disk_generation > 0 OR revert_disk > 0 OR reverting_to IS NOT NULL;
