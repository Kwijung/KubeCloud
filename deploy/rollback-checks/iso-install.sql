-- Rows here exist only on the version with ISO installs: VMs that still have an ISO in a CD-ROM. An older version
-- deleting one would leave the CD-ROM's copy of the ISO behind, and could not take it out.
SELECT id, name FROM virtual_machines
WHERE install_iso_attached OR driver_iso_image_id IS NOT NULL;
