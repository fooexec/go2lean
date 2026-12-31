/* A driver for kharness's tests: a character device, PM, an RTC, a work,
 * a timer and two sysfs attributes. */
#include <stdlib.h>
#include "lht_kernel.h"

typedef long long my_loff_t;
struct device {
  void *drvdata;
};
struct platform_device {
  struct device dev;
};
struct platform_driver {
  int (*probe)(struct platform_device *);
  int (*remove)(struct platform_device *);
  void (*shutdown)(struct platform_device *);
};
struct inode;
struct file {
  void *private_data;
};
struct file_operations {
  void *owner;
  int (*open)(struct inode *, struct file *);
  long (*read)(struct file *, char *, unsigned long, my_loff_t *);
  long (*write)(struct file *, const char *, unsigned long, my_loff_t *);
  long (*unlocked_ioctl)(struct file *, unsigned int, unsigned long);
  long (*compat_ioctl)(struct file *, unsigned int, unsigned long);
  int (*release)(struct inode *, struct file *);
};
struct dev_pm_ops {
  int (*suspend)(struct device *);
  int (*resume)(struct device *);
  int (*runtime_suspend)(struct device *);
  int (*runtime_resume)(struct device *);
};
struct rtc_time {
  int tm_sec;
};
struct rtc_class_ops {
  int (*read_time)(struct device *, struct rtc_time *);
  int (*set_time)(struct device *, struct rtc_time *);
};
struct device_attribute {
  long (*show)(struct device *, struct device_attribute *, char *);
  long (*store)(struct device *, struct device_attribute *, const char *, unsigned long);
};

struct drv {
  struct mutex lock;
  struct work_struct work;
  struct timer_list timer;
  int val;
};

static void drv_work(struct work_struct *w) { (void)w; }
static void drv_timer(struct timer_list *t) { (void)t; }
static int drv_open(struct inode *i, struct file *f) { (void)i; f->private_data = 0; return 0; }
static long drv_read(struct file *f, char *b, unsigned long n, my_loff_t *pos) { (void)f; (void)b; (void)pos; return (long)n; }
static long drv_write(struct file *f, const char *b, unsigned long n, my_loff_t *pos) { (void)f; (void)b; (void)pos; return (long)n; }
static long drv_ioctl(struct file *f, unsigned int cmd, unsigned long arg) { (void)f; (void)cmd; (void)arg; return 0; }
static int drv_release(struct inode *i, struct file *f) { (void)i; (void)f; return 0; }
static int drv_suspend(struct device *d) { (void)d; return 0; }
static int drv_resume(struct device *d) { (void)d; return 0; }
static int drv_read_time(struct device *d, struct rtc_time *t) { (void)d; t->tm_sec = 0; return 0; }
static int drv_set_time(struct device *d, struct rtc_time *t) { (void)d; (void)t; return 0; }
static long val_show(struct device *d, struct device_attribute *a, char *b) { (void)d; (void)a; b[0] = '0'; return 1; }
static long val_store(struct device *d, struct device_attribute *a, const char *b, unsigned long n) { (void)d; (void)a; (void)b; return (long)n; }
static long name_show(struct device *d, struct device_attribute *a, char *b) { (void)d; (void)a; b[0] = 'x'; return 1; }

static const struct file_operations drv_fops = {
  .owner = 0,
  .open = drv_open,
  .read = drv_read,
  .write = drv_write,
  .unlocked_ioctl = drv_ioctl,
  .compat_ioctl = drv_ioctl,
  .release = drv_release,
};
static const struct dev_pm_ops drv_pm = {
  .suspend = drv_suspend,
  .resume = drv_resume,
  .runtime_suspend = drv_suspend,
  .runtime_resume = drv_resume,
};
static const struct rtc_class_ops drv_rtc = {
  .read_time = drv_read_time,
  .set_time = drv_set_time,
};
static struct device_attribute drv_attrs[] = {
  { .show = val_show, .store = val_store },
  { .show = name_show },
};

static int drv_probe(struct platform_device *pdev) {
  struct drv *d = calloc(1, sizeof(*d));
  if (!d)
    return -12;
  mutex_init(&d->lock);
  INIT_WORK(&d->work, drv_work);
  timer_setup(&d->timer, drv_timer, 0);
  pdev->dev.drvdata = d;
  return 0;
}
static int drv_remove(struct platform_device *pdev) {
  free(pdev->dev.drvdata);
  return 0;
}
static void drv_shutdown(struct platform_device *pdev) { (void)pdev; }

static struct platform_driver drv_driver = {
  .probe = drv_probe,
  .remove = drv_remove,
  .shutdown = drv_shutdown,
};
