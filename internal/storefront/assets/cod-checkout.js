(function () {
  function genUUID() {
    if (window.crypto && typeof window.crypto.randomUUID === 'function') {
      return window.crypto.randomUUID();
    }
    return 'xxxxxxxx-xxxx-4xxx-yxxx-xxxxxxxxxxxx'.replace(/[xy]/g, function (c) {
      var r = (Math.random() * 16) | 0;
      return (c === 'x' ? r : (r & 3) | 8).toString(16);
    });
  }

  function getCookie(name) {
    var prefix = name + '=';
    var parts = (document.cookie || '').split(';');
    for (var i = 0; i < parts.length; i++) {
      var item = parts[i].trim();
      if (item.indexOf(prefix) === 0) {
        try {
          return decodeURIComponent(item.slice(prefix.length));
        } catch (_) {
          return item.slice(prefix.length);
        }
      }
    }
    return '';
  }

  function getQueryParam(name) {
    try {
      return new URLSearchParams(window.location.search).get(name) || '';
    } catch (_) {
      return '';
    }
  }

  function readTrackingIds() {
    var fbp = getCookie('_fbp');
    var fbc = getCookie('_fbc');
    if (!fbc) {
      var fbclid = getQueryParam('fbclid');
      if (fbclid) fbc = 'fb.1.' + Date.now() + '.' + fbclid;
    }
    var ttp = getCookie('_ttp');
    var ttclid = getQueryParam('ttclid') || getCookie('ttclid');
    return { fbp: fbp, fbc: fbc, ttp: ttp, ttclid: ttclid };
  }

  function isPreviewMode() {
    if (document.body && document.body.getAttribute('data-preview') === 'true') {
      return true;
    }
    return !!document.querySelector('[data-cod-form][data-preview="true"]');
  }

  function getSlugPrefix() {
    var m = (window.location.pathname || '').match(/^(\/s\/[^\/]+)/);
    return m ? m[1] : '';
  }

  function sendBeaconEvent(eventName, eventId, extra) {
    var ids = readTrackingIds();
    var body = {
      event_name: eventName,
      event_id: eventId,
      event_source_url: window.location.href
    };
    if (ids.fbp) body.fbp = ids.fbp;
    if (ids.fbc) body.fbc = ids.fbc;
    if (ids.ttp) body.ttp = ids.ttp;
    if (ids.ttclid) body.ttclid = ids.ttclid;
    if (extra) {
      if (extra.content_name) body.content_name = extra.content_name;
      if (extra.value_dzd > 0) body.value_dzd = extra.value_dzd;
    }
    var raw = JSON.stringify(body);
    var beaconUrl = getSlugPrefix() + '/e';
    if (navigator.sendBeacon) {
      navigator.sendBeacon(beaconUrl, new Blob([raw], { type: 'application/json' }));
    } else if (window.fetch) {
      fetch(beaconUrl, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: raw,
        keepalive: true
      }).catch(function () {});
    }
  }

  function trackPageAndViewContent() {
    if (window.__stPageTracked || isPreviewMode()) return;
    window.__stPageTracked = true;

    var pvId = genUUID();
    if (typeof window.fbq === 'function') {
      window.fbq('track', 'PageView', {}, { eventID: pvId });
    }
    if (window.ttq && typeof window.ttq.page === 'function') {
      window.ttq.page({ event_id: pvId });
    }
    sendBeaconEvent('PageView', pvId);

    var form = document.querySelector('[data-cod-form]');
    var valueDZD = form ? (parseInt(form.getAttribute('data-unit-price') || '0', 10) || 0) : 0;
    var currency = (form && form.getAttribute('data-currency')) || 'DZD';
    var contentName = document.title || '';
    var vcId = genUUID();
    if (typeof window.fbq === 'function') {
      window.fbq('track', 'ViewContent', {
        content_name: contentName,
        content_type: 'product',
        value: valueDZD,
        currency: currency
      }, { eventID: vcId });
    }
    if (window.ttq && typeof window.ttq.track === 'function') {
      window.ttq.track('ViewContent', {
        content_name: contentName,
        content_type: 'product',
        value: valueDZD,
        currency: currency
      }, { event_id: vcId });
    }
    sendBeaconEvent('ViewContent', vcId, {
      content_name: contentName,
      value_dzd: valueDZD
    });
  }

  if (document.readyState === 'loading') {
    document.addEventListener('DOMContentLoaded', trackPageAndViewContent);
  } else {
    trackPageAndViewContent();
  }

  document.addEventListener('alpine:init', function () {
    window.Alpine.data('codCheckout', function (cfg) {
      cfg = cfg || {};
      return {
        loadedAt: Date.now(),
        locale: cfg.locale || 'ar',
        currency: cfg.currency || 'DZD',
        unitPrice: Number(cfg.unitPrice || 0),
        isPreview: !!cfg.isPreview,
        actionUrl: (function () {
          var url = cfg.actionUrl || '/api/public/orders';
          var prefix = getSlugPrefix();
          if (prefix && url.indexOf('/') === 0 && url.indexOf(prefix + '/') !== 0) {
            return prefix + url;
          }
          return url;
        })(),
        geoUrl: cfg.geoUrl || '/data/dz-geo-v1.json',

        selectedPackId: '',
        packPrice: null,
        packQty: 1,
        packFreeShipping: false,

        selectedVariant: cfg.defaultVariant || '',
        quantity: 1,

        customerName: '',
        customerPhone: '',
        wilayaCode: '',
        commune: '',
        address: '',
        deliveryType: 'home',
        website: '',

        geoLoaded: false,
        geoLoading: false,
        communes: [],
        stopDeskAvailable: true,
        submitting: false,
        errorMsg: '',

        init: function () {
          var self = this;
          var syncPack = function (input) {
            if (!input) return;
            self.selectedPackId = input.value || '';
            self.packPrice = parseInt(input.getAttribute('data-pack-price') || '0', 10) || 0;
            self.packQty = Math.max(1, parseInt(input.getAttribute('data-pack-qty') || '1', 10) || 1);
            self.packFreeShipping = input.getAttribute('data-pack-free-shipping') === 'true';
            self.quantity = self.packQty;
          };

          var radios = document.querySelectorAll('input[name="offer_pack_id"]');
          for (var i = 0; i < radios.length; i++) {
            if (radios[i].checked) syncPack(radios[i]);
            radios[i].addEventListener('change', function (ev) {
              syncPack(ev.target);
            });
          }

          window.addEventListener('cod-pack-selected', function (ev) {
            if (ev.detail && ev.detail.input) syncPack(ev.detail.input);
          });
        },

        selectVariant: function (v) {
          this.selectedVariant = v;
        },

        ensureGeo: function () {
          var self = this;
          if (window.__dzGeoCache) {
            self.geoLoaded = true;
            return Promise.resolve(window.__dzGeoCache);
          }
          if (window.__dzGeoPromise) {
            return window.__dzGeoPromise.then(function (d) {
              self.geoLoaded = true;
              return d;
            });
          }
          self.geoLoading = true;
          window.__dzGeoPromise = fetch(self.geoUrl, { credentials: 'same-origin' })
            .then(function (r) {
              if (!r.ok) throw new Error('geo load failed');
              return r.json();
            })
            .then(function (d) {
              window.__dzGeoCache = d;
              self.geoLoaded = true;
              self.geoLoading = false;
              return d;
            })
            .catch(function () {
              self.geoLoading = false;
              window.__dzGeoPromise = null;
              return null;
            });
          return window.__dzGeoPromise;
        },

        onWilayaChange: function () {
          var self = this;
          self.commune = '';
          self.communes = [];
          self.stopDeskAvailable = true;
          var code = parseInt(self.wilayaCode, 10);
          if (!code) return;

          self.ensureGeo().then(function (geo) {
            if (!geo || !Array.isArray(geo.wilayas)) return;
            for (var i = 0; i < geo.wilayas.length; i++) {
              if (geo.wilayas[i].code === code) {
                self.communes = geo.wilayas[i].communes || [];
                break;
              }
            }
            self.updateStopDeskAvailability();
          });
        },

        onCommuneChange: function () {
          this.updateStopDeskAvailability();
        },

        updateStopDeskAvailability: function () {
          if (!this.commune || !this.communes.length) {
            this.stopDeskAvailable = true;
            return;
          }
          var found = null;
          for (var i = 0; i < this.communes.length; i++) {
            var c = this.communes[i];
            if (c.name_fr === this.commune || c.name_ar === this.commune) {
              found = c;
              break;
            }
          }
          this.stopDeskAvailable = found ? !!found.has_stopdesk : true;
          if (!this.stopDeskAvailable && this.deliveryType === 'stop_desk') {
            this.deliveryType = 'home';
          }
        },

        communeLabel: function (c) {
          return this.locale === 'fr' ? c.name_fr : c.name_ar;
        },

        get subtotal() {
          if (this.selectedPackId && this.packPrice !== null) {
            return this.packPrice;
          }
          var q = Math.max(1, parseInt(this.quantity, 10) || 1);
          return this.unitPrice * q;
        },

        get shipping() {
          if (this.packFreeShipping) return 0;
          var sel = this.$refs && this.$refs.wilayaSelect;
          if (!sel || sel.selectedIndex <= 0) return 0;
          var opt = sel.options[sel.selectedIndex];
          if (!opt) return 0;
          var attr = this.deliveryType === 'stop_desk' ? 'data-stop-desk-fee' : 'data-home-fee';
          return parseInt(opt.getAttribute(attr) || '0', 10) || 0;
        },

        get total() {
          return this.subtotal + this.shipping;
        },

        formatPrice: function (n) {
          var v = Math.max(0, Math.round(Number(n) || 0));
          return String(v).replace(/\B(?=(\d{3})+(?!\d))/g, ' ') + ' ' + this.currency;
        },

        submitOrder: function (ev) {
          ev.preventDefault();
          if (this.isPreview || this.submitting) return;
          this.errorMsg = '';

          var form = ev.target;
          var eventIdEl = form.querySelector('[data-cod-event-id]');
          var eventId = eventIdEl && eventIdEl.value ? eventIdEl.value : '';
          if (!eventId) {
            eventId = genUUID();
            if (eventIdEl) eventIdEl.value = eventId;
          }

          var turnstileEl = form.querySelector('input[name="cf-turnstile-response"]');
          var turnstileToken = turnstileEl ? turnstileEl.value : '';
          var ids = readTrackingIds();

          var payload = {
            customer_name: this.customerName,
            customer_phone: this.customerPhone,
            wilaya_code: parseInt(this.wilayaCode, 10) || 0,
            commune: this.commune,
            address: this.address,
            delivery_type: this.stopDeskAvailable ? this.deliveryType : 'home',
            selected_pack_id: this.selectedPackId,
            variant: this.selectedVariant,
            quantity: Math.max(1, parseInt(this.quantity, 10) || 1),
            event_id: eventId,
            meta_fbp: ids.fbp,
            meta_fbc: ids.fbc,
            tiktok_ttp: ids.ttp,
            tiktok_ttclid: ids.ttclid,
            website: this.website,
            fill_time_ms: Date.now() - this.loadedAt,
            cf_turnstile_response: turnstileToken
          };

          var self = this;
          self.submitting = true;
          fetch(self.actionUrl, {
            method: 'POST',
            headers: {
              'Content-Type': 'application/json',
              'Accept': 'application/json'
            },
            body: JSON.stringify(payload)
          })
            .then(function (res) {
              return res.json().catch(function () { return {}; }).then(function (data) {
                return { ok: res.ok, data: data };
              });
            })
            .then(function (result) {
              self.submitting = false;
              if (!result.ok) {
                self.errorMsg = (result.data && result.data.error) ||
                  (self.locale === 'fr' ? 'Veuillez vérifier vos informations.' : 'يرجى التحقق من المعلومات المدخلة.');
                return;
              }
              var purchaseEventId = (result.data && result.data.tracking_event_id) || eventId;
              var purchaseValue = (result.data && result.data.total_dzd) || self.total;
              var pixelFired = false;
              if (typeof window.fbq === 'function') {
                window.fbq('track', 'Purchase', {
                  value: purchaseValue,
                  currency: self.currency,
                  content_name: document.title || '',
                  content_type: 'product',
                  num_items: payload.quantity
                }, { eventID: purchaseEventId });
                pixelFired = true;
              }
              if (window.ttq && typeof window.ttq.track === 'function') {
                window.ttq.track('Purchase', {
                  value: purchaseValue,
                  currency: self.currency,
                  content_name: document.title || '',
                  content_type: 'product',
                  quantity: payload.quantity,
                  order_id: (result.data && result.data.order_number) || ''
                }, { event_id: purchaseEventId });
                pixelFired = true;
              }
              if (result.data && result.data.thank_you_url) {
                if (pixelFired) {
                  setTimeout(function () {
                    window.location.assign(result.data.thank_you_url);
                  }, 150);
                } else {
                  window.location.assign(result.data.thank_you_url);
                }
              }
            })
            .catch(function () {
              self.submitting = false;
              self.errorMsg = self.locale === 'fr'
                ? 'Erreur réseau, veuillez réessayer.'
                : 'حدث خطأ في الاتصال، يرجى المحاولة مجدداً.';
            });
        }
      };
    });
  });
})();
